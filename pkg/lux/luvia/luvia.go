package luvia

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/auth"
	"github.com/light-speak/luxo/pkg/lux/env"
	"github.com/light-speak/luxo/pkg/lux/i18n"
	"golang.org/x/net/http/httpguts"
)

// Gateway is the Luvia API gateway.
type Gateway struct {
	Router          *api.Router
	modules         []string
	server          gatewayHTTPRuntime
	shutdowns       []func(context.Context) error
	metrics         *MetricsCollector
	registrar       *GatewayRegistrar
	dependencyStats lux.RuntimeDependencyStatsProvider
}

// New creates a new Luvia gateway.
func New() *Gateway {
	return newGateway(api.NewRouter())
}

// NewWithOptions creates a gateway with explicitly owned runtime dependencies.
func NewWithOptions(options api.RouterOptions) *Gateway {
	return newGateway(api.NewRouterWithOptions(options))
}

func newGateway(router *api.Router) *Gateway {
	router.IdentityExtractor = func(ctx context.Context) any {
		// An anonymous identity must not become a non-nil interface holding a nil pointer.
		if identity := Identity(ctx); identity != nil {
			return identity
		}
		return nil
	}
	router.InternalRequestContext = internalRequestContext
	return &Gateway{
		Router: router,
	}
}

func internalRequestContext(ctx context.Context, bearerToken string) (context.Context, error) {
	cfg, err := auth.LoadConfig()
	if err != nil {
		return nil, err
	}
	data, err := auth.VerifyCached(cfg, bearerToken)
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, identityKey, &data)
	return context.WithValue(ctx, bearerTokenCtxKey{}, bearerToken), nil
}

// AddModule registers a module name for display.
func (g *Gateway) AddModule(name string) {
	g.modules = append(g.modules, name)
}

// SetRuntimeDependencyStatsProvider enables out-of-band dependency health snapshots.
func (g *Gateway) SetRuntimeDependencyStatsProvider(provider lux.RuntimeDependencyStatsProvider) {
	g.dependencyStats = provider
}

// RegisterShutdown adds a transport to the gateway's graceful shutdown.
// Register before serving. The functions run alongside HTTP shutdown, after
// readiness is withdrawn, and must honor the shared context deadline.
func (g *Gateway) RegisterShutdown(shutdown func(context.Context) error) {
	if shutdown != nil {
		g.shutdowns = append(g.shutdowns, shutdown)
	}
}

// Serve starts the HTTP/2 server with graceful shutdown support.
// Default: h2c (HTTP/2 cleartext, no TLS, zero config).
// If APP_TLS_CERT and APP_TLS_KEY are set, uses HTTP/2 with TLS.
// Handles SIGTERM/SIGINT for graceful shutdown — drains active connections.
func (g *Gateway) Serve(version string) error {
	return g.serveWithSignals(version, nil)
}

// ServeWithReadiness starts the gateway with a GET /ready endpoint. Each check
// must honor context cancellation and report an error for an unavailable
// dependency. Nil checks are ignored. Without checks, /ready tracks shutdown.
func (g *Gateway) ServeWithReadiness(version string, checks ...func(context.Context) error) error {
	return g.serveWithSignals(version, newReadiness(checks))
}

func (g *Gateway) serveWithSignals(version string, readiness readinessLifecycle) error {
	// Register before startup so signals received while initializing are retained.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(quit)
	return g.serve(version, quit, readiness)
}

func (g *Gateway) serve(version string, quit <-chan os.Signal, readiness readinessLifecycle) (serveResult error) {
	// Logs are best-effort diagnostics, but drain failures remain visible to the
	// process owner. This also releases the worker when startup fails.
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := g.Router.CloseRequestLogs(ctx); err != nil {
			serveResult = errors.Join(serveResult, fmt.Errorf("request log shutdown: %w", err))
		}
	}()
	if readiness != nil {
		defer readiness.stop()
	}
	// Generated modules can already be listening on LRPC when HTTP
	// validation or binding fails. Revoke those listeners on every exit.
	started := false
	defer func() {
		if !started && len(g.shutdowns) != 0 {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			serveResult = errors.Join(serveResult, g.shutdown(ctx))
		}
	}()
	shutdownTimeout, err := positiveDurationEnv("GRACEFUL_TIMEOUT", 30*time.Second)
	if err != nil {
		return err
	}
	if err := validateDeploymentMode(); err != nil {
		return err
	}
	if err := validateJWTConfig(); err != nil {
		return err
	}
	if os.Getenv("LUXO_STUDIO_URL") != "" && os.Getenv("LUXO_API_KEY") != "" {
		if _, err := studioURLFromEnv(); err != nil {
			return err
		}
		if _, err := studioProjectIDFromEnv(); err != nil {
			return err
		}
	}
	mux, port, err := g.buildMux(version, readiness)
	if err != nil {
		return err
	}
	if err := g.Router.Prepare(); err != nil {
		return err
	}
	addr := ":" + port

	// Install metrics before the server can receive requests.
	g.metrics = NewMetricsCollector()
	if g.metrics != nil {
		g.Router.SetMetricsCollector(g.metrics)
	}
	defer g.closeIntegrations()

	certFile := envOr("APP_TLS_CERT", "")
	keyFile := envOr("APP_TLS_KEY", "")

	server, serveErr, err := startGatewayServerWithBodyLimits(addr, mux, certFile, keyFile, g.Router.BodyLimits())
	if err != nil {
		return err
	}
	// Report the TCP listener's port, including when the OS chose it.
	addr = server.Addr[strings.LastIndexByte(server.Addr, ':'):]
	g.registrar = newGatewayRegistrarWithDependencyStats(addr[1:], version, g.dependencyStats)
	if certFile != "" && keyFile != "" {
		fmt.Printf("  Listening on https://localhost%s (HTTP/2 + TLS)\n\n", addr)
	} else {
		fmt.Printf("  Listening on http://localhost%s (HTTP/2 h2c)\n\n", addr)
	}

	g.server = server
	started = true
	return g.waitForShutdown(quit, serveErr, shutdownTimeout, readiness)
}

func validateDeploymentMode() error {
	mode := envOr("DEPLOY_MODE", "embedded")
	if mode != "embedded" && mode != "cluster" {
		return fmt.Errorf("DEPLOY_MODE must be embedded or cluster, got %q / DEPLOY_MODE 必须是 embedded 或 cluster，得到 %q", mode, mode)
	}
	return nil
}

func validateJWTConfig() error {
	if _, configured := env.Get("JWT_SECRET"); !configured {
		return nil
	}
	if _, err := auth.LoadConfig(); err != nil {
		return fmt.Errorf("invalid JWT configuration: %w", err)
	}
	return nil
}

func (g *Gateway) closeIntegrations() {
	mc, gr := g.metrics, g.registrar
	if mc == nil && gr == nil {
		return
	}
	// Studio is best effort. Share four seconds after transport shutdown,
	// leaving the separate five-second request log drain within Helm's 10s.
	deadline := time.Now().Add(4 * time.Second)
	if gr == nil {
		mc.closeBy(deadline)
		return
	}

	// Studio authenticates every batch against the live node. Stop heartbeats
	// now, but keep that row until the final export finishes or uses its share.
	first := gr.stop()
	if first && mc != nil {
		mc.closeBy(deadline.Add(-time.Second))
	}
	if first {
		go gr.finishClose(deadline)
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-gr.done:
	case <-timer.C:
	}
}

func startGatewayServer(addr string, mux http.Handler, certFile, keyFile string) (*gatewayHTTPServer, <-chan error, error) {
	return startGatewayServerWithBodyLimits(addr, mux, certFile, keyFile, api.BodyLimits{RequestBytes: api.MaxRequestBodySize, ResponseBytes: api.DefaultResponseBodySize})
}

func startGatewayServerWithBodyLimits(addr string, mux http.Handler, certFile, keyFile string, body api.BodyLimits) (*gatewayHTTPServer, <-chan error, error) {
	timeouts, err := serverTimeoutsFromEnv()
	if err != nil {
		return nil, nil, err
	}
	useTLS := certFile != ""
	if useTLS != (keyFile != "") {
		return nil, nil, fmt.Errorf("APP_TLS_CERT and APP_TLS_KEY must be configured together")
	}
	h2, err := newGatewayHTTPTransport(mux, timeouts, body)
	if err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	gateway := &gatewayHTTPServer{h2: h2, Server: http.Server{
		Addr:         gatewayBoundAddress(listener.Addr()),
		Handler:      mux,
		ReadTimeout:  timeouts.read,
		WriteTimeout: timeouts.write,
		IdleTimeout:  timeouts.idle,
	}}
	server := &gateway.Server
	if h2 == nil {
		protocols := &gateway.protocols
		protocols.SetHTTP1(true)
		protocols.SetHTTP2(true)
		protocols.SetUnencryptedHTTP2(true)
		server.Protocols = protocols
	}
	if useTLS {
		certificate, loadErr := tls.LoadX509KeyPair(certFile, keyFile)
		if loadErr != nil {
			listener.Close()
			return nil, nil, fmt.Errorf("load TLS certificate: %w", loadErr)
		}
		server.TLSConfig = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}
	}
	return startConfiguredGatewayServer(listener, gateway, useTLS)
}

// Format the bound endpoint once, without separate IP and port strings.
// TCPAddr.String renders mapped IPv4 as IPv4 and preserves explicit zones.
func gatewayBoundAddress(addr net.Addr) string {
	if tcp, ok := addr.(*net.TCPAddr); ok && tcp != nil && tcp.Zone == "" {
		endpoint := tcp.AddrPort()
		if endpoint.IsValid() {
			return netip.AddrPortFrom(endpoint.Addr().Unmap(), endpoint.Port()).String()
		}
	}
	return addr.String()
}

type serverTimeouts struct {
	read  time.Duration
	write time.Duration
	idle  time.Duration
}

func serverTimeoutsFromEnv() (serverTimeouts, error) {
	read, err := positiveDurationEnv("TIMEOUT_READ", 30*time.Second)
	if err != nil {
		return serverTimeouts{}, err
	}
	write, err := positiveDurationEnv("TIMEOUT_WRITE", 30*time.Second)
	if err != nil {
		return serverTimeouts{}, err
	}
	idle, err := positiveDurationEnv("TIMEOUT_IDLE", 120*time.Second)
	if err != nil {
		return serverTimeouts{}, err
	}
	return serverTimeouts{read: read, write: write, idle: idle}, nil
}

func positiveDurationEnv(name string, fallback time.Duration) (time.Duration, error) {
	value := envOr(name, "")
	if value == "" {
		return fallback, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration, got %q / %s 必须是正时长，得到 %q", name, value, name, value)
	}
	return duration, nil
}

// waitForShutdown blocks until SIGTERM, SIGINT, or a server failure, then gracefully shuts down.
func (g *Gateway) waitForShutdown(quit <-chan os.Signal, serveErr <-chan error, timeout time.Duration, readiness readinessLifecycle) error {
	var serveFailure error
	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			serveFailure = fmt.Errorf("serve: %w", err)
		}
		serveErr = nil
	case sig := <-quit:
		fmt.Printf("\n  Received %s, shutting down...\n", sig)
	}
	if readiness != nil {
		readiness.stop()
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := g.shutdown(ctx); err != nil {
		return errors.Join(serveFailure, fmt.Errorf("shutdown: %w", err))
	}
	if serveErr != nil {
		if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
	}
	if serveFailure == nil {
		fmt.Println("  Server stopped gracefully.")
	}
	return serveFailure
}

func (g *Gateway) shutdown(ctx context.Context) error {
	results := make([]error, len(g.shutdowns)+2)
	var group sync.WaitGroup
	for i, shutdown := range g.shutdowns {
		group.Go(func() { results[i] = shutdown(ctx) })
	}
	if g.Router != nil {
		group.Go(func() { results[len(g.shutdowns)+1] = g.Router.ShutdownWebSockets(ctx) })
	}
	if g.server != nil {
		results[len(g.shutdowns)] = g.server.Shutdown(ctx)
	}
	group.Wait()
	return errors.Join(results...)
}

// buildMux creates the HTTP mux with all routes and middleware.
// Returns the mux and the port string. Extracted for testability.
func (g *Gateway) buildMux(version string, readiness http.Handler) (*http.ServeMux, string, error) {
	appEnv := envOr("APP_ENV", "")
	if err := configureAPITransport(g.Router, envOr("LUXO_API_TRANSPORT", ""), appEnv); err != nil {
		return nil, "", err
	}
	policy, err := configureWebSocketOrigins(g.Router, envOr("CORS_ORIGIN", "*"))
	if err != nil {
		return nil, "", fmt.Errorf("CORS_ORIGIN: %w", err)
	}
	g.Router.Version = version
	port := envOr("APP_PORT", "4000")
	mode := envOr("DEPLOY_MODE", "embedded")

	// Build DB display string from DATABASE_* fields
	dbHost := envOr("DATABASE_HOST", "")
	dbPort := envOr("DATABASE_PORT", "5432")
	dbUser := envOr("DATABASE_USER", "")
	dbPrefix := envOr("DATABASE_PREFIX", "")
	dbDisplay := ""
	if dbHost != "" {
		dbDisplay = fmt.Sprintf("%s@%s:%s/%s", dbUser, dbHost, dbPort, dbPrefix)
	}

	printBanner(version, port, mode, dbDisplay, g.modules)

	mux := http.NewServeMux()
	mux.HandleFunc("/health", handleHealth)
	if readiness != nil {
		mux.Handle("GET /ready", readiness)
	}

	// i18n — load translations (non-fatal if missing)
	translator := i18n.New(envOr("APP_LOCALE", "en"))
	if err := translator.LoadDir("i18n"); err == nil {
		g.Router.SetTranslator(translator)
	}

	// Dev mode
	if appEnv == "development" {
		g.Router.SetDevMode(true)
	}
	g.Router.SetDebugTraceKey(envOr("LUXO_API_KEY", ""))

	// Schema introspection key
	if key := envOr("INTROSPECTION_KEY", ""); key != "" {
		g.Router.IntrospectionKey = key
	}

	// Middleware chain: CORS → trace → auth → router
	var handler http.Handler = g.Router
	handler = api.TraceMiddleware(handler)
	if _, configured := env.Get("JWT_SECRET"); configured {
		jwtCfg, err := auth.LoadConfig()
		if err == nil {
			handler = AuthMiddleware(jwtCfg, handler)
		}
	}
	handler = corsMiddleware(handler, policy)
	mux.Handle("/luvia", handler)

	return mux, port, nil
}

func configureAPITransport(router *api.Router, policy, appEnv string) error {
	switch policy {
	case "":
		return nil
	case "both":
		router.SetBinaryOnly(false)
	case "binary-only":
		router.SetBinaryOnly(true)
	case "auto":
		if appEnv != "development" && appEnv != "production" {
			return fmt.Errorf("LUXO_API_TRANSPORT=auto requires APP_ENV=development or APP_ENV=production, got %q", appEnv)
		}
		router.SetBinaryOnly(appEnv == "production")
	default:
		return fmt.Errorf("LUXO_API_TRANSPORT must be auto, both, or binary-only, got %q", policy)
	}
	return nil
}

func configureWebSocketOrigins(router *api.Router, configured string) (*api.OriginPolicy, error) {
	policy, err := api.ParseOriginPolicy(configured)
	if err != nil {
		return nil, err
	}
	router.SetOriginPolicy(policy)
	return policy, nil
}

const corsRequestHeaders = "Content-Type, Authorization, X-Luxo-Mode, X-Request-Id, X-Luxo-Client, X-Luxo-Client-Version, " +
	api.DebugTraceRequestHeader + ", " + api.DebugTraceKeyHeader + ", " + api.DebugTraceEnvelopeHeader

const corsResponseHeaders = "Content-Encoding, X-Luxo-Mode, X-Trace-Id, " +
	api.TraceIDFailureHeader + ", " + api.DebugTraceResponseHeader + ", Server-Timing"

// corsMiddleware handles CORS preflight, response headers, and security headers (XSS, CSP, etc.).
// Configurable via CORS_ORIGIN env var (default: "*").
func corsMiddleware(next http.Handler, policy *api.OriginPolicy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Security headers — XSS, clickjacking, MIME sniffing protection
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-XSS-Protection", "1; mode=block")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		if !httpguts.HeaderValuesContainsToken(w.Header().Values("Vary"), "Origin") {
			w.Header().Add("Vary", "Origin")
		}
		origin, allowed := policy.Match(r)
		if !allowed {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}

		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", corsRequestHeaders)
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Header.Get("Origin") != "" {
			w.Header().Set("Access-Control-Expose-Headers", corsResponseHeaders)
		}
		next.ServeHTTP(w, r)
	})
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

func envOr(key, fallback string) string {
	return env.GetOrDefault(key, fallback)
}

func printBanner(version, port, mode, dbURL string, modules []string) {
	fmt.Print(buildBanner(version, port, mode, dbURL, modules))
}

// buildBanner builds the full banner string without printing it.
func buildBanner(version, port, mode, dbURL string, modules []string) string {
	rgb := func(r, g, b int) string {
		return fmt.Sprintf("\033[38;2;%d;%d;%dm", r, g, b)
	}
	reset := "\033[0m"
	dim := "\033[2m"
	bold := "\033[1m"
	gold := rgb(245, 166, 35)
	purple := rgb(142, 68, 173)
	red := rgb(231, 76, 60)

	var sb strings.Builder

	banner := []string{
		" █     █   █ █   █  ███ ",
		" █     █   █  █ █  █   █",
		" █     █   █   █   █   █",
		" █     █   █  █ █  █   █",
		" ████   ███  █   █  ███ ",
	}
	sb.WriteByte('\n')
	for _, line := range banner {
		sb.WriteString(buildGradientLine(line, rgb))
		sb.WriteString(reset)
		sb.WriteByte('\n')
	}
	fmt.Fprintf(&sb, "  %sVersion%s  %s\n\n", dim, reset, version)

	fmt.Fprintf(&sb, "  %sMode%s       %s\n", dim, reset, mode)
	fmt.Fprintf(&sb, "  %sPort%s       %s%s%s\n", dim, reset, bold, port, reset)

	if dbURL != "" {
		fmt.Fprintf(&sb, "  %sDatabase%s   %s%s%s\n", dim, reset, purple, maskDSN(dbURL), reset)
	} else {
		fmt.Fprintf(&sb, "  %sDatabase%s   %s(not configured)%s\n", dim, reset, red, reset)
	}

	fmt.Fprintf(&sb, "\n  %s%sLuvia Gateway%s\n", bold, gold, reset)

	if len(modules) == 0 {
		fmt.Fprintf(&sb, "    %s(no modules)%s\n", dim, reset)
	}
	for _, m := range modules {
		fmt.Fprintf(&sb, "    %s->%s %s\n", gold, reset, m)
	}

	sb.WriteByte('\n')
	return sb.String()
}

// buildGradientLine builds a gradient-colored line string without printing it.
func buildGradientLine(line string, rgb func(int, int, int) string) string {
	type color struct{ r, g, b int }
	stops := []color{
		{0x2C, 0x3E, 0x50},
		{0x8E, 0x44, 0xAD},
		{0xE7, 0x4C, 0x3C},
		{0xF5, 0xA6, 0x23},
	}
	n := len(line)
	if n == 0 {
		return ""
	}
	if n == 1 {
		return rgb(stops[0].r, stops[0].g, stops[0].b) + line
	}
	var sb strings.Builder
	for i, ch := range line {
		t := float64(i) / float64(n-1) * float64(len(stops)-1)
		seg := int(t)
		if seg >= len(stops)-1 {
			seg = len(stops) - 2
		}
		f := t - float64(seg)
		r := int(float64(stops[seg].r)*(1-f) + float64(stops[seg+1].r)*f)
		g := int(float64(stops[seg].g)*(1-f) + float64(stops[seg+1].g)*f)
		b := int(float64(stops[seg].b)*(1-f) + float64(stops[seg+1].b)*f)
		fmt.Fprintf(&sb, "%s%c", rgb(r, g, b), ch)
	}
	return sb.String()
}

func maskDSN(dsn string) string {
	at := strings.Index(dsn, "@")
	if at < 0 {
		return dsn
	}
	prefix := dsn[:at]
	colon := strings.LastIndex(prefix, ":")
	if colon < 0 {
		return dsn
	}
	return prefix[:colon+1] + "***" + dsn[at:]
}

// DiscoverModules finds module names from origin/*.luxo files.
func DiscoverModules() []string {
	entries, err := os.ReadDir("origin")
	if err != nil {
		return nil
	}
	var modules []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".luxo") {
			name := strings.TrimSuffix(e.Name(), ".luxo")
			modules = append(modules, name)
		}
	}
	return modules
}
