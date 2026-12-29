package codegen

import (
	"bytes"
	"fmt"

	"github.com/light-speak/luxo/pkg/semantic"
)

// EntryBackends is an immutable build selection, not runtime configuration.
// Empty or "none" disables an optional component. Used events/cache require
// an explicit backend. Rate limits default to per-process memory and cannot
// be disabled. Connection addresses never choose an adapter.
type EntryBackends struct {
	rpc           *compiledRPCModules
	serviceLayout *ServiceLayout
	Events        string
	Queue         string
	Cache         string
	RateLimit     string
}

// WithServiceLayout returns a build selection using the supplied Go package layout.
func (selection EntryBackends) WithServiceLayout(layout *ServiceLayout) EntryBackends {
	selection.serviceLayout = layout
	return selection
}

// WithRateLimit returns a build selection for the requested quota backend.
// A CLI linked against an older core can detect support before generation.
func (selection EntryBackends) WithRateLimit(backend string) (EntryBackends, error) {
	if err := validateRateLimitBackend(backend); err != nil {
		return EntryBackends{}, err
	}
	selection.RateLimit = backend
	return selection, nil
}

func validateRateLimitBackend(backend string) error {
	switch backend {
	case "", "memory", "redis":
		return nil
	default:
		return fmt.Errorf("codegen: unsupported rate limit backend %q (use memory or redis)", backend)
	}
}

// Validate rejects unsupported selections before any entry is emitted.
func (selection EntryBackends) Validate(result *semantic.Result) error {
	_, err := selection.validatedModules(result)
	return err
}

func (selection EntryBackends) validatedModules(result *semantic.Result) ([]moduleInfo, error) {
	if result == nil {
		return nil, fmt.Errorf("codegen: backend selection requires a semantic result")
	}
	for _, component := range []struct{ name, value, remote string }{
		{"events", selection.Events, "nats"}, {"queue", selection.Queue, "nats"}, {"cache", selection.Cache, "redis"},
	} {
		switch component.value {
		case "", "none", "memory", component.remote:
		default:
			return nil, fmt.Errorf("codegen: unsupported %s backend %q", component.name, component.value)
		}
	}
	if err := validateRateLimitBackend(selection.RateLimit); err != nil {
		return nil, err
	}
	modules := collectModules(result)
	events, _ := entryCapabilities(modules)
	if events && !backendEnabled(selection.Events) {
		return nil, fmt.Errorf("codegen: events/streams require an explicit memory or nats build backend")
	}
	if modulesNeedCache(modules) && !backendEnabled(selection.Cache) {
		return nil, fmt.Errorf("codegen: @cache requires an explicit memory or redis build backend")
	}
	return modules, nil
}

func writeCacheBackendImport(b *bytes.Buffer, backend string) {
	path := "github.com/light-speak/luxo/pkg/lux/cache"
	if backend == "redis" {
		path += "/redis"
	}
	fmt.Fprintf(b, "\t%q\n", path)
}

func backendEnabled(value string) bool { return value != "" && value != "none" }

func entryBackendSelection(options []EntryBackends) (EntryBackends, error) {
	if len(options) > 1 {
		return EntryBackends{}, fmt.Errorf("codegen: exactly one backend selection is allowed")
	}
	if len(options) == 1 {
		return options[0], nil
	}
	return EntryBackends{}, nil
}

func writeBackendGuard(b *bytes.Buffer, name, selection string) {
	if !backendEnabled(selection) {
		selection = "none"
	}
	writeStartupRegistration(b, "backend selection", fmt.Sprintf("env.CheckBackend(%q, %q)", name, selection))
}

func writeSelectedEventBus(b *bytes.Buffer, selection string) {
	writeBackendGuard(b, "LUXO_EVENT_BACKEND", selection)
	if selection == "memory" {
		b.WriteString("\teventBus := event.NewChanBus(256)\n")
		writeBackendCleanup(b, "eventBus", "event bus")
		return
	}
	writeRequiredNATSURL(b, "eventURL")
	writeBackendInitialization(b, "eventBus", "event.NewNATSBus(eventURL)")
	writeBackendCleanup(b, "eventBus", "event bus")
}

func writeSelectedQueue(b *bytes.Buffer, selection string) {
	writeBackendGuard(b, "LUXO_QUEUE_BACKEND", selection)
	if !backendEnabled(selection) {
		return
	}
	if selection == "memory" {
		writeBackendInitialization(b, "taskQueue", "queue.NewMemoryQueue(queue.DefaultConfig())")
	} else {
		writeRequiredNATSURL(b, "queueURL")
		writeBackendInitialization(b, "taskQueue", "natsqueue.NewNATSQueue(queueURL, queue.DefaultConfig())")
	}
	writeBackendCleanup(b, "taskQueue", "task queue")
}

// Report shutdown errors without skipping the remaining deferred cleanup.
func writeBackendCleanup(b *bytes.Buffer, variable, label string) {
	fmt.Fprintf(b, "\tdefer func() {\n\t\tif err := %s.Close(); err != nil {\n\t\t\tfmt.Fprintln(os.Stderr, %q, err)\n\t\t}\n\t}()\n\n", variable, "error: close "+label+":")
}

func writeRequiredNATSURL(b *bytes.Buffer, variable string) {
	fmt.Fprintf(b, "\t%s, err := env.Required(\"NATS_URL\")\n", variable)
	b.WriteString("\tif err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }\n")
}

func writeEventBackendImport(b *bytes.Buffer, backend string) {
	path := "github.com/light-speak/luxo/pkg/lux/event"
	if backend == "nats" {
		path = "github.com/light-speak/luxo/pkg/lux/nats/event"
	}
	fmt.Fprintf(b, "\tevent %q\n", path)
}

func writeQueueBackendImports(b *bytes.Buffer, backend string) {
	if !backendEnabled(backend) {
		return
	}
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/queue\"\n")
	if backend == "nats" {
		b.WriteString("\tnatsqueue \"github.com/light-speak/luxo/pkg/lux/nats/queue\"\n")
	}
}

const natsJetStreamReadinessEnv = "LUXO_NATS_JETSTREAM_READINESS"

type entryReadiness struct {
	database       string
	eventNATS      bool
	queueNATS      bool
	rateLimitRedis bool
}

func (p entryReadiness) enabled() bool {
	return p.database != "" || p.eventNATS || p.queueNATS || p.rateLimitRedis
}

func (p entryReadiness) writeArguments(b *bytes.Buffer) {
	if p.database != "" {
		b.WriteString(", ")
		b.WriteString(p.database)
	}
	if p.rateLimitRedis {
		b.WriteString(", rateLimitStore.CheckReady")
	}
	if p.eventNATS {
		b.WriteString(", eventBus.CheckReady")
	}
	if p.queueNATS {
		b.WriteString(", queueReadiness")
	}
}

func (p entryReadiness) writeQueueSelection(b *bytes.Buffer) {
	if p.queueNATS {
		writeBackendInitialization(b, "queueReadiness", "taskQueue.ReadinessProbe(env.GetOrDefault(\""+natsJetStreamReadinessEnv+"\", \"false\"))")
	}
}

// Only wire dependencies used by the public routes on this particular entry.
type routerBackends struct {
	cache     string
	rateLimit string
}

func (selection EntryBackends) router(cache, limits bool) routerBackends {
	var selected routerBackends
	if cache {
		selected.cache = selection.Cache
	}
	if limits {
		selected.rateLimit = selection.RateLimit
		if selected.rateLimit == "" {
			selected.rateLimit = "memory"
		}
	}
	return selected
}

func (r routerBackends) shared() bool { return r.rateLimit == "redis" }

func (r routerBackends) writeImports(b *bytes.Buffer, needsAPI bool) {
	if needsAPI || r.cache != "" || r.shared() {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/api\"\n")
	}
	if r.cache == "memory" {
		writeCacheBackendImport(b, "memory")
	}
	if r.cache == "redis" || r.shared() {
		writeCacheBackendImport(b, "redis")
	}
}

// Reject a mismatched build or an unavailable limiter before auto-migration.
func (r routerBackends) writeRateLimit(b *bytes.Buffer) {
	if r.rateLimit != "" {
		writeBackendGuard(b, "LUXO_RATE_LIMIT_BACKEND", r.rateLimit)
	}
	if r.shared() {
		b.WriteString("\trateLimitStore, err := redis.OpenRateLimit(context.Background())\n")
		b.WriteString("\tentrypoint.ExitOnError(\"fatal: rate limit:\", err)\n")
		writeBackendCleanup(b, "rateLimitStore", "rate limit store")
	}
}

func (r routerBackends) writeGateway(b *bytes.Buffer, service string) {
	if r.cache == "" && !r.shared() {
		b.WriteString("\tgw := luvia.New()\n")
		return
	}
	if r.cache != "" {
		writeResponseCache(b, service, r.cache)
	}
	b.WriteString("\toptions := api.RouterOptionsFromEnv()\n")
	if r.cache != "" {
		b.WriteString("\toptions.ResponseCache = responseCache\n")
	}
	if r.shared() {
		b.WriteString("\toptions.RateLimitBackend = rateLimitStore\n")
	}
	b.WriteString("\tgw := luvia.NewWithOptions(options)\n")
}
