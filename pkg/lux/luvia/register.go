package luvia

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux"
)

const defaultGatewayVersion = "dev"

type cpuSampler struct {
	mu              sync.Mutex
	lastBusySeconds float64
	lastSampleAt    time.Time
}

func (s *cpuSampler) percent() float64 {
	return s.percentAt(runtimeBusySeconds(), time.Now(), runtime.GOMAXPROCS(0))
}

func (s *cpuSampler) percentAt(busySeconds float64, sampledAt time.Time, processors int) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	previousBusy := s.lastBusySeconds
	previousAt := s.lastSampleAt
	s.lastBusySeconds = busySeconds
	s.lastSampleAt = sampledAt
	if previousAt.IsZero() || processors <= 0 || busySeconds < previousBusy {
		return 0
	}
	elapsed := sampledAt.Sub(previousAt).Seconds()
	if elapsed <= 0 {
		return 0
	}
	percent := (busySeconds - previousBusy) / elapsed / float64(processors) * 100
	if percent > 100 {
		return 100
	}
	return percent
}

func runtimeBusySeconds() float64 {
	samples := []metrics.Sample{
		{Name: "/cpu/classes/total:cpu-seconds"},
		{Name: "/cpu/classes/idle:cpu-seconds"},
	}
	metrics.Read(samples)
	return samples[0].Value.Float64() - samples[1].Value.Float64()
}

// GatewayRegistrar handles auto-registration and heartbeat with Luxo Studio.
type GatewayRegistrar struct {
	studioURL       string
	apiKey          string
	projectID       string
	instanceID      string
	nodeType        string
	nodeName        string
	endpoint        string
	introKey        string
	version         string
	startedAt       time.Time
	cpu             cpuSampler
	done            chan struct{} // Closed after the single deregistration attempt.
	ctx             context.Context
	cancel          context.CancelFunc
	stopping        atomic.Bool
	worker          sync.WaitGroup
	registered      bool // Owned by the registration worker.
	client          *http.Client
	dependencyStats lux.RuntimeDependencyStatsProvider
}

// NewGatewayRegistrar creates a registrar from environment variables.
// Returns nil if LUXO_STUDIO_URL or LUXO_API_KEY is not set.
func NewGatewayRegistrar(port string) *GatewayRegistrar {
	return newGatewayRegistrar(port, defaultGatewayVersion)
}

func newGatewayRegistrar(port, version string) *GatewayRegistrar {
	return newGatewayRegistrarWithDependencyStats(port, version, nil)
}

func newGatewayRegistrarWithDependencyStats(port, version string, dependencyStats lux.RuntimeDependencyStatsProvider) *GatewayRegistrar {
	studioURL := os.Getenv("LUXO_STUDIO_URL")
	apiKey := os.Getenv("LUXO_API_KEY")
	if studioURL == "" || apiKey == "" {
		return nil
	}
	studioURL, err := studioURLFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[studio] %v\n", err)
		return nil
	}
	projectID, err := studioProjectIDFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[studio] %v\n", err)
		return nil
	}
	// instanceID identifies this gateway in the Gateway table (must be unique
	// across instances of the same project). Honor LUXO_INSTANCE_ID first so
	// operators can pin a stable value (e.g. K8s pod name / CI build id); fall
	// back to os.Hostname() and strip macOS's noisy ".local" Bonjour suffix
	// so developer machines don't show up as "MyMac.local".
	instanceID := gatewayInstanceID()
	nodeType := gatewayNodeType()
	nodeName := os.Getenv("LUXO_SERVICE_NAME")
	if nodeName == "" {
		nodeName = instanceID
	}

	// Use LUXO_GATEWAY_ENDPOINT env for explicit endpoint; fall back to hostname:port.
	// Supports both http and https depending on the deployment environment.
	endpoint := os.Getenv("LUXO_GATEWAY_ENDPOINT")
	if endpoint == "" {
		endpoint = fmt.Sprintf("http://%s:%s", instanceID, port)
	}

	ctx, cancel := context.WithCancel(context.Background())
	gr := &GatewayRegistrar{
		studioURL:  studioURL,
		apiKey:     apiKey,
		projectID:  projectID,
		instanceID: instanceID,
		nodeType:   nodeType,
		nodeName:   nodeName,
		endpoint:   endpoint,
		// Report our own introspection key so Studio can fetch this service's
		// schema (schema browser / playground). Empty means introspection is
		// disabled here and Studio keeps whatever key it already stored.
		introKey:        os.Getenv("INTROSPECTION_KEY"),
		version:         version,
		startedAt:       time.Now(),
		done:            make(chan struct{}),
		ctx:             ctx,
		cancel:          cancel,
		client:          newStudioHTTPClient(),
		dependencyStats: dependencyStats,
	}
	gr.cpu.percent()

	// Register async — don't block gateway boot
	gr.worker.Add(1)
	go func() {
		defer gr.worker.Done()
		gr.refreshRegistration()
		gr.heartbeatLoop()
	}()

	return gr
}

func studioProjectIDFromEnv() (string, error) {
	value := os.Getenv("LUXO_PROJECT_ID")
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil || len(value) != 36 || id.String() != strings.ToLower(value) {
		return "", fmt.Errorf("LUXO_PROJECT_ID must be a non-zero project UUID from Studio, not a numeric database ID")
	}
	return id.String(), nil
}

func gatewayInstanceID() string {
	if instanceID := os.Getenv("LUXO_INSTANCE_ID"); instanceID != "" {
		return instanceID
	}
	instanceID, _ := os.Hostname()
	return strings.TrimSuffix(instanceID, ".local")
}

func gatewayNodeType() string {
	if strings.EqualFold(os.Getenv("LUXO_NODE_TYPE"), "service") {
		return "service"
	}
	return "gateway"
}

// Close stops the heartbeat loop and attempts to remove the node from Studio's
// live registry. Concurrent callers wait for the same deregistration attempt.
func (gr *GatewayRegistrar) Close() {
	if gr.stop() {
		gr.finishClose(time.Time{})
	} else {
		<-gr.done
	}
}

// The first caller owns the final export and deregistration. Other callers
// join the same shutdown without issuing another delete for this instance.
func (gr *GatewayRegistrar) stop() bool {
	if !gr.stopping.CompareAndSwap(false, true) {
		return false
	}
	if gr.cancel != nil {
		gr.cancel()
	}
	return true
}

func (gr *GatewayRegistrar) finishClose(deadline time.Time) {
	defer close(gr.done)
	// Waiting prevents a delayed startup registration from recreating the node
	// after graceful deregistration has completed.
	gr.worker.Wait()
	gr.deregister(deadline)
}

func (gr *GatewayRegistrar) register() bool {
	body, err := gr.encodeRegistration()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gateway] registration encoding failed: %v\n", err)
		return false
	}

	req, err := http.NewRequestWithContext(gr.requestContext(), http.MethodPost, gr.studioURL+"/luvia", bytes.NewReader(body))
	if err != nil || req.Context().Err() != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+gr.apiKey)

	resp, err := gr.client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gateway] register failed: %v\n", err)
		return false
	}
	resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		fmt.Fprintf(os.Stderr, "[gateway] register failed: HTTP %d\n", resp.StatusCode)
		return false
	}
	fmt.Fprintf(os.Stderr, "[gateway] registered as %s\n", gr.instanceID)
	return true
}

func (gr *GatewayRegistrar) heartbeatLoop() {
	gr.heartbeatLoopEvery(30 * time.Second)
}

func (gr *GatewayRegistrar) requestContext() context.Context {
	// Package-internal standalone registrars may have no background worker.
	if gr.ctx == nil {
		return context.Background()
	}
	return gr.ctx
}

// refreshRegistration retries the handshake before renewing the lease.
// Studio being unavailable at startup must not turn an unregistered node into
// a heartbeat-only client. This runs outside the application request path.
func (gr *GatewayRegistrar) refreshRegistration() {
	if !gr.registered {
		gr.registered = gr.register()
		if !gr.registered {
			return
		}
	}
	gr.heartbeat()
}

func (gr *GatewayRegistrar) heartbeatLoopEvery(interval time.Duration) {
	stop := gr.requestContext().Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			gr.refreshRegistration()
		case <-stop:
			return
		}
	}
}

func (gr *GatewayRegistrar) heartbeat() {
	// A registration can be acknowledged after the worker was stopped.
	if gr.requestContext().Err() != nil {
		return
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	memMB := float64(m.Alloc) / 1024 / 1024

	dependencies := make([]lux.RuntimeDependencyStats, 0)
	if gr.dependencyStats != nil {
		ctx, cancel := context.WithTimeout(gr.requestContext(), 2*time.Second)
		dependencies = gr.dependencyStats.RuntimeDependencies(ctx)
		cancel()
	}
	body, err := gr.encodeHeartbeat(memMB, gr.cpu.percent(), time.Since(gr.startedAt), dependencies)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gateway] heartbeat encoding failed: %v\n", err)
		return
	}

	req, err := http.NewRequestWithContext(gr.requestContext(), http.MethodPost, gr.studioURL+"/luvia", bytes.NewReader(body))
	if err != nil || req.Context().Err() != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+gr.apiKey)

	resp, err := gr.client.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		gr.registered = gr.register()
	}
}

func (gr *GatewayRegistrar) deregister(deadline time.Time) {
	if gr.studioURL == "" || gr.client == nil {
		return
	}
	// The registration worker may have consumed part or all of the gateway
	// budget. A standalone registrar still has its two-second request limit.
	now := time.Now()
	if !deadline.IsZero() && !now.Before(deadline) {
		return
	}
	if limit := now.Add(2 * time.Second); deadline.IsZero() || limit.Before(deadline) {
		deadline = limit
	}
	body, err := gr.encodeDeregistration()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gateway] deregistration encoding failed: %v\n", err)
		return
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gr.studioURL+"/luvia", bytes.NewReader(body))
	if err != nil || ctx.Err() != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+gr.apiKey)
	resp, err := gr.client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}
