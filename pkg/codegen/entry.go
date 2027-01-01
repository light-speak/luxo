package codegen

import (
	"bytes"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

type moduleInfo struct {
	remoteMethods      map[string][]string
	name               string
	hasRuntime         bool // has executable or storage declarations, not only shared types
	hasDatabase        bool // requires the configured database adapter
	hasCrud            bool
	hasFieldEncryption bool
	hasLoaders         bool
	hasExtend          bool // has cross-module extend (needs remote loaders in cluster mode)
	hasEvents          bool
	emitsEvents        bool
	hasServiceFns      bool
	hasSchema          bool // has models or APIs (generates RegisterSchema)
	hasUnaryAPIs       bool // needs RegisterHandlers wiring even without @crud
	hasStreams         bool
	hasCache           bool
	hasRateLimit       bool
	nativeStreams      []string
	hasBatchRPC        bool // owns a model exposed through an internal batch endpoint
	hasRemoteLoad      bool // owns named load endpoints used by another module
	hasFederation      bool // owns at least one cross-module relation resolver
}

func collectModules(result *semantic.Result) []moduleInfo {
	enums := collectEnums(result)

	// Group files by module name (directory or single file)
	indices := make(map[string]int)
	modelOwners := make(map[string]string)
	var modules []moduleInfo
	for _, file := range result.Files {
		modName := moduleNameFromFile(file.Name)
		index, exists := indices[modName]
		if !exists {
			index = len(modules)
			indices[modName] = index
			modules = append(modules, moduleInfo{name: modName})
		}
		collectModuleFileInfo(&modules[index], file, modName, enums, modelOwners)
	}
	var hasCrossModuleExtends bool
	for _, file := range result.Files {
		if len(file.Extends) == 0 {
			continue
		}
		sourceModule := moduleNameFromFile(file.Name)
		for _, ext := range file.Extends {
			owner := modelOwners[ext.Name]
			if owner == sourceModule {
				continue
			}
			hasCrossModuleExtends = true
			source := &modules[indices[sourceModule]]
			source.hasLoaders = true
			source.hasExtend = true
			if owner != "" {
				modules[indices[owner]].hasBatchRPC = true
				source.expectLoader(owner, "svc:batchLoad:"+ext.Name)
			}
		}
	}
	if hasCrossModuleExtends {
		markFederationModules(result, modules, indices, enums)
	}
	for _, call := range collectLoadCalls(result) {
		source := &modules[indices[call.sourceModule]]
		source.hasLoaders = true
		if owner := modelOwners[call.modelName]; owner != "" && owner != call.sourceModule {
			source.hasExtend = true
			if len(call.argNames) == 0 {
				modules[indices[owner]].hasBatchRPC = true
				source.expectLoader(owner, "svc:batchLoad:"+call.modelName)
			} else {
				modules[indices[owner]].hasRemoteLoad = true
				source.expectLoader(owner, loadServiceName(call))
			}
		}
	}

	runtimeModules := modules[:0]
	for _, module := range modules {
		if module.hasRuntime {
			module.hasDatabase = module.hasDatabase || module.hasLoaders
			runtimeModules = append(runtimeModules, module)
		}
	}
	clear(modules[len(runtimeModules):])
	if len(runtimeModules) == 0 {
		return nil
	}
	return runtimeModules
}

func markFederationModules(result *semantic.Result, modules []moduleInfo, indices map[string]int, enums map[string]bool) {
	candidates := make(map[int][]*ast.File)
	for _, file := range result.Files {
		index := indices[moduleNameFromFile(file.Name)]
		if modules[index].hasExtend {
			candidates[index] = append(candidates[index], file)
		}
	}
	g := defaultGenerator()
	_, fields := g.schemaModelOwnership(result)
	g.events = &EventContext{ModelFields: fields}
	for index, files := range candidates {
		module := &semantic.Result{Files: files}
		_, models := collectHandlerModels(module)
		modules[index].hasFederation = len(g.collectResolveEndpoints(module, models, enums)) > 0
	}
}

func collectModuleFileInfo(info *moduleInfo, file *ast.File, moduleName string, enums map[string]bool, modelOwners map[string]string) {
	info.hasRuntime = info.hasRuntime || len(file.Models)+len(file.Extends)+len(file.APIs)+len(file.Functions)+len(file.Events)+len(file.Listeners)+len(file.Middlewares) > 0
	info.hasDatabase = info.hasDatabase || fileAppUsesDatabase(file)
	for _, model := range file.Models {
		modelOwners[model.Name] = moduleName
		info.hasFieldEncryption = info.hasFieldEncryption || hasEncryptedFields(model.Fields)
		if hasDirective(model.Directives, "crud") {
			info.hasCrud = true
			info.hasBatchRPC = info.hasBatchRPC || declaredKeyName(model.Fields) != ""
		}
		if len(analyzeRelations(model, enums)) > 0 {
			info.hasLoaders = true
		}
	}
	info.hasEvents = info.hasEvents || len(file.Events) > 0 || len(file.Listeners) > 0
	info.emitsEvents = info.emitsEvents || fileEmitsEvents(file)
	info.hasSchema = info.hasSchema || len(file.Models) > 0 || len(file.APIs) > 0
	info.hasCache = info.hasCache || apisHaveDirective(file.APIs, "cache")
	for _, api := range file.APIs {
		info.hasRateLimit = info.hasRateLimit || hasDirective(api.Directives, "rateLimit")
		if !hasDirective(api.Directives, "stream") {
			info.hasUnaryAPIs = true
			continue
		}
		info.hasStreams = true
		if hasDirective(api.Directives, "native") {
			info.nativeStreams = append(info.nativeStreams, api.Name)
		}
	}
	info.hasServiceFns = info.hasServiceFns || functionsHaveDirective(file.Functions, "service")
	info.hasSchema = info.hasSchema || info.hasServiceFns
}

func apisHaveDirective(apis []*ast.ApiDecl, name string) bool {
	for _, api := range apis {
		if hasDirective(api.Directives, name) {
			return true
		}
	}
	return false
}

func functionsHaveDirective(functions []*ast.FnDecl, name string) bool {
	for _, function := range functions {
		if hasDirective(function.Directives, name) {
			return true
		}
	}
	return false
}

func fileEmitsEvents(file *ast.File) bool {
	for _, api := range file.APIs {
		if api.Body != nil && stmtsContainEmit(api.Body.Stmts) {
			return true
		}
	}
	for _, fn := range file.Functions {
		if fn.Body != nil && stmtsContainEmit(fn.Body.Stmts) {
			return true
		}
	}
	for _, middleware := range file.Middlewares {
		if middleware.Body != nil && stmtsContainEmit(middleware.Body.Stmts) {
			return true
		}
	}
	return false
}

// moduleNameFromFile extracts the module name from a file path.
// "origin/user.luxo" → "user"
// "origin/user/model.luxo" → "user"
func moduleNameFromFile(path string) string {
	return semantic.FileToModule(path).Name
}

// emitEntryFile produces lucis/app/main.gen.go — the embedded entry point
// that imports all modules, registers handlers, and starts the Luvia gateway.
func emitEntryFile(modules []moduleInfo, modulePath string, backends EntryBackends, plans ...embeddedLoaderPlan) []byte {
	if len(modules) == 0 {
		return nil
	}
	var embedded embeddedLoaderPlan
	if len(plans) != 0 {
		embedded = plans[0]
	}

	var b bytes.Buffer
	anyDatabase := modulesNeedDatabase(modules)
	anyEvents, anyServiceFns := entryCapabilities(modules)
	needsRPC := entryNeedsRPC(modules, anyServiceFns)
	if anyDatabase || needsRPC {
		b.Grow(3 << 10)
	} else {
		b.Grow(2 << 10)
	}
	b.WriteString("// Code generated by luxo. DO NOT EDIT.\n")
	b.WriteString("// Source: main.gen.go\n\n")
	b.WriteString("package main\n\n")
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	b.WriteString("\t\"fmt\"\n")
	b.WriteString("\t\"os\"\n\n")

	writeEntryModuleImports(&b, modules, modulePath)
	anyLoaders := modulesNeedLoaders(modules)

	if anyDatabase {
		b.WriteString("\n\t\"github.com/light-speak/luxo/pkg/lux\"\n")
	}
	if anyLoaders {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/dataloader\"\n")
	}
	embedded.writeImports(&b)
	b.WriteString(entryStartupImport)
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/env\"\n")
	router := backends.router(modulesNeedCache(modules), modulesNeedRateLimit(modules))
	router.writeImports(&b, false)
	if anyEvents {
		writeEventBackendImport(&b, backends.Events)
	}
	b.WriteString(entryProtocolImports)
	encrypted := modulesUseFieldEncryption(modules)
	writeEncryptionImport(&b, encrypted)
	if anyDatabase {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/pg/migrate\"\n")
		b.WriteString("\tpg \"github.com/light-speak/luxo/pkg/lux/pg\"\n")
	}
	writeQueueBackendImports(&b, backends.Queue)
	if needsRPC {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/rpc\"\n")
	}
	b.WriteString(")\n\n")

	// Version variable
	b.WriteString("var Version = \"dev\"\n\n")

	b.WriteString("func main() {\n")
	writeContractExport(&b, modules, rpcApplication, "", "")
	b.WriteString("\tctx := context.Background()\n\n")
	b.WriteString(entryDotEnvLoad)
	writeEncryptionPreflight(&b, encrypted)

	router.writeRateLimit(&b)
	if anyDatabase {
		writeAutoMigration(&b)
	}
	router.writeGateway(&b, "embedded")
	writeEmbeddedGatewaySchema(&b, modules)

	writeModuleApps(&b, modules)
	writeDataLoaderWiring(&b, modules, embedded)
	if anyEvents {
		writeEventBusWiring(&b, modules, backends.Events)
	}
	writeQueueWiring(&b, modules, backends.Queue)

	hasRPC := writeEmbeddedGatewayWiring(&b, modules, anyServiceFns)

	probes := entryReadiness{eventNATS: anyEvents && backends.Events == "nats", queueNATS: backends.Queue == "nats", rateLimitRedis: router.shared()}
	if anyDatabase {
		probes.database = "db.CheckReady"
	}
	writeEmbeddedServe(&b, probes, hasRPC)
	b.WriteString("}\n")
	embedded.writeBindings(&b, modules)

	return b.Bytes()
}

func writeEmbeddedServe(b *bytes.Buffer, probes entryReadiness, hasRPC bool) {
	probes.writeQueueSelection(b)
	if hasRPC {
		writeEmbeddedRPCServe(b, probes)
	} else if probes.rateLimitRedis {
		// Both deploy modes use the same local public routes without an RPC listener.
		b.WriteString("\tentrypoint.ExitOnError(\"fatal:\", gw.ServeWithReadiness(Version")
		probes.writeArguments(b)
		b.WriteString("))\n")
		return
	} else if probes.enabled() {
		b.WriteString("\tif deployMode == \"embedded\" {\n")
		b.WriteString("\t\terr = gw.ServeWithReadiness(Version")
		probes.writeArguments(b)
		b.WriteString(")\n")
		b.WriteString("\t} else {\n\t\terr = gw.Serve(Version)\n\t}\n")
	} else {
		b.WriteString("\tentrypoint.ExitOnError(\"fatal:\", gw.Serve(Version))\n")
		return
	}
	b.WriteString("\tentrypoint.ExitOnError(\"fatal:\", err)\n")
}

// Register shutdown before accepting RPC work in either cluster entry point.
func writeRPCListener(b *bytes.Buffer) {
	b.WriteString("\trpcServer := rpc.NewServer(gw.Router)\n")
	b.WriteString("\tgw.RegisterShutdown(rpcServer.Shutdown)\n")
	b.WriteString("\tgo func() {\n")
	b.WriteString("\t\tif err := rpcServer.ListenAndServe(\":\" + env.GetOrDefault(\"LUXO_PORT\", \"9000\")); err != nil {\n")
	b.WriteString("\t\t\tfmt.Fprintf(os.Stderr, \"rpc: %v\\n\", err)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}()\n")
}

func writeEmbeddedRPCServe(b *bytes.Buffer, probes entryReadiness) {
	b.WriteString("\t// RPC server — only in cluster mode (other services call via Luxo protocol)\n")
	b.WriteString("\tif deployMode == \"cluster\" {\n")
	writeRPCListener(b)
	b.WriteString("\t\terr = gw.ServeWithReadiness(Version, rpcServer.CheckReady")
	probes.writeArguments(b)
	b.WriteString(")\n")
	if probes.enabled() {
		b.WriteString("\t} else if deployMode == \"embedded\" {\n")
		b.WriteString("\t\terr = gw.ServeWithReadiness(Version")
		probes.writeArguments(b)
		b.WriteString(")\n")
	}
	b.WriteString("\t} else {\n\t\terr = gw.Serve(Version)\n\t}\n")
}

// GenerateEntryFileChecked generates and validates the embedded entry point.
func GenerateEntryFileChecked(result *semantic.Result, modulePath string, options ...EntryBackends) ([]byte, error) {
	result, err := prepareEntryCompilation(result)
	if err != nil {
		return nil, err
	}
	backends, err := entryBackendSelection(options)
	if err != nil {
		return nil, err
	}
	modules, err := backends.validatedModules(result)
	if err != nil {
		return nil, err
	}
	return emitCompiledEntryFile(result, modules, modulePath, backends)
}

func emitCompiledEntryFile(result *semantic.Result, modules []moduleInfo, modulePath string, backends EntryBackends) ([]byte, error) {
	embedded, err := planEmbeddedLoaders(result, modules, modulePath)
	if err != nil {
		return nil, err
	}
	source := emitEntryFile(modules, modulePath, backends, embedded)
	if source == nil {
		return nil, nil
	}
	return formatGeneratedWithIdentifiers(source, needsUnicodeGoExports(result))
}

func writeAutoMigration(b *bytes.Buffer) {
	writeBackendGuard(b, "DATABASE_DRIVER", string(DriverPG))
	b.WriteString("\tswitch autoMigrate := env.GetOrDefault(\"AUTO_MIGRATE\", \"true\"); autoMigrate {\n")
	b.WriteString("\tcase \"true\":\n")
	b.WriteString("\t\tentrypoint.ExitOnError(\"fatal: ensure db:\", migrate.EnsureDatabase(ctx))\n")
	b.WriteString("\t\tmigrator, err := migrate.New(ctx, \"migrations\")\n")
	b.WriteString("\t\tif err == nil {\n")
	b.WriteString("\t\t\tapplied, upErr := migrator.Up(ctx)\n")
	b.WriteString("\t\t\tif upErr == nil && len(applied) > 0 {\n")
	b.WriteString("\t\t\t\tfmt.Fprintf(os.Stderr, \"migrate: applied %d migration(s)\\n\", len(applied))\n")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t\tmigrator.Close()\n")
	b.WriteString("\t\t\terr = upErr\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\tentrypoint.ExitOnError(\"fatal: migrate:\", err)\n")
	b.WriteString("\tcase \"false\":\n")
	b.WriteString("\tdefault:\n")
	b.WriteString("\t\tfmt.Fprintf(os.Stderr, \"fatal: AUTO_MIGRATE must be true or false, got %q\\n\", autoMigrate)\n")
	b.WriteString("\t\tos.Exit(1)\n")
	b.WriteString("\t}\n\n")
}

func writeEntryModuleImports(b *bytes.Buffer, modules []moduleInfo, modulePath string) {
	for _, module := range modules {
		writeEntryModuleImport(b, module.name, modulePath, "luxo")
	}
	for _, module := range modules {
		writeEntryModuleImport(b, module.name, modulePath, "resolver")
	}
}

func writeEntryModuleImport(b *bytes.Buffer, name, modulePath, part string) {
	b.WriteByte('\t')
	b.WriteString(name)
	b.WriteByte('_')
	b.WriteString(part)
	b.WriteString(" \"")
	b.WriteString(modulePath)
	b.WriteString("/service/")
	b.WriteString(name)
	b.WriteByte('/')
	b.WriteString(part)
	b.WriteString("\"\n")
}

func entryCapabilities(modules []moduleInfo) (hasEvents, hasServiceFunctions bool) {
	for _, module := range modules {
		hasEvents = hasEvents || module.usesEventBus()
		hasServiceFunctions = hasServiceFunctions || module.hasServiceFns
	}
	return hasEvents, hasServiceFunctions
}

func (module moduleInfo) usesEventBus() bool {
	return module.hasEvents || module.emitsEvents || module.hasStreams
}

func entryNeedsRPC(modules []moduleInfo, hasServiceFunctions bool) bool {
	if hasServiceFunctions {
		return true
	}
	for _, module := range modules {
		if module.hasExtend || module.hasBatchRPC || module.hasRemoteLoad {
			return true
		}
	}
	return false
}

func writeEmbeddedGatewayWiring(b *bytes.Buffer, modules []moduleInfo, hasServiceFunctions bool) bool {
	for _, module := range modules {
		fmt.Fprintf(b, "\tgw.AddModule(%q)\n", module.name)
		if module.hasCrud || module.hasUnaryAPIs {
			writeStartupRegistration(b, "handlers", fmt.Sprintf("%s_luxo.RegisterHandlers(gw.Router, %sApp)", module.name, module.name))
		}
		if module.hasStreams {
			resolver := "nil"
			if len(module.nativeStreams) > 0 {
				resolver = module.name + "App.Resolver"
			}
			writeStreamRegistration(b, module.name, resolver)
		}
	}
	return writeEmbeddedRPCRegistration(b, modules, hasServiceFunctions)
}

func writeEmbeddedGatewaySchema(b *bytes.Buffer, modules []moduleInfo) {
	for _, module := range modules {
		if module.hasSchema {
			writeStartupRegistration(b, "schema", fmt.Sprintf("%s_luxo.RegisterSchema(gw.Router.Schema)", module.name))
		}
	}
	b.WriteString("\n")
}

func modulesNeedRateLimit(modules []moduleInfo) bool {
	for _, module := range modules {
		if module.hasRateLimit {
			return true
		}
	}
	return false
}

func modulesNeedCache(modules []moduleInfo) bool {
	for _, module := range modules {
		if module.hasCache {
			return true
		}
	}
	return false
}

func writeResponseCache(b *bytes.Buffer, service, backend string) {
	writeBackendGuard(b, "LUXO_CACHE_BACKEND", backend)
	opener := "cache.OpenMemory"
	if backend == "redis" {
		opener = "redis.Open"
	}
	fmt.Fprintf(b, "\tresponseCache, err := api.NewResponseCacheFromEnv(ctx, %q, %s)\n", service, opener)
	b.WriteString("\tentrypoint.ExitOnError(\"fatal: response cache:\", err)\n")
	b.WriteString("\tdefer responseCache.Close()\n")

}

func writeEmbeddedRPCRegistration(b *bytes.Buffer, modules []moduleInfo, hasServiceFunctions bool) bool {
	hasEndpoints := hasServiceFunctions
	for _, module := range modules {
		hasEndpoints = hasEndpoints || module.hasBatchRPC || module.hasRemoteLoad
	}
	if !hasEndpoints {
		return false
	}
	b.WriteString("\t// RPC endpoints — registered on router for both embedded and cluster modes\n")
	for _, module := range modules {
		if module.hasServiceFns {
			writeStartupRegistration(b, "service functions", fmt.Sprintf("%s_luxo.RegisterServiceFns(gw.Router, %sApp)", module.name, module.name))
		}
	}
	for _, module := range modules {
		if module.hasBatchRPC {
			writeStartupRegistration(b, "batch loaders", fmt.Sprintf("%s_luxo.RegisterBatchLoaders(gw.Router, %sApp)", module.name, module.name))
		}
		if module.hasRemoteLoad {
			writeStartupRegistration(b, "remote loaders", fmt.Sprintf("%s_luxo.RegisterRemoteLoaders(gw.Router, %sApp)", module.name, module.name))
		}
		if module.hasFederation {
			writeStartupRegistration(b, "federation resolvers", fmt.Sprintf("%s_luxo.RegisterFederationResolvers(gw.Router, %sApp)", module.name, module.name))
		}
	}
	b.WriteString("\n")
	return true
}

func writeModuleApps(b *bytes.Buffer, modules []moduleInfo) {
	if modulesNeedDatabase(modules) {
		// Embedded mode: all modules share one DB connection pool
		b.WriteString("\tcfg := lux.DBConfigFromEnv()\n")
		b.WriteString("\tdb, err := pg.NewDBWithConfig(ctx, cfg.ConnectionString(), cfg)\n")
		b.WriteString("\tentrypoint.ExitOnError(\"fatal: database:\", err)\n")
		b.WriteString("\tdefer db.Close()\n\n")
		b.WriteString("\tgw.SetRuntimeDependencyStatsProvider(db)\n\n")
	}

	for _, m := range modules {
		if m.hasDatabase {
			fmt.Fprintf(b, "\t%sApp := %s_luxo.NewFromDB(db)\n", m.name, m.name)
		} else {
			writeStatelessModuleApp(b, m.name)
		}
	}
	b.WriteString("\n")
	for _, m := range modules {
		fmt.Fprintf(b, "\t%s_resolver.Setup(%sApp)\n", m.name, m.name)
	}
	b.WriteString("\n")
}

func writeDataLoaderWiring(b *bytes.Buffer, modules []moduleInfo, embedded embeddedLoaderPlan) {
	b.WriteString("\tdeployMode := env.GetOrDefault(\"DEPLOY_MODE\", \"embedded\")\n")
	b.WriteString("\tif deployMode != \"embedded\" && deployMode != \"cluster\" {\n")
	b.WriteString("\t\tfmt.Fprintf(os.Stderr, \"fatal: DEPLOY_MODE must be embedded or cluster, got %q\\n\", deployMode)\n")
	b.WriteString("\t\tos.Exit(1)\n")
	b.WriteString("\t}\n")
	if !modulesNeedLoaders(modules) {
		b.WriteString("\n")
		return
	}
	b.WriteString("\tdlCfg := dataloader.DefaultConfig()\n\n")

	// Check if any module has cross-module extends (needs remote loaders in cluster mode)
	hasRemote := false
	for _, m := range modules {
		if m.hasExtend {
			hasRemote = true
			break
		}
	}

	if hasRemote {
		b.WriteString("\tif deployMode == \"cluster\" {\n")
		b.WriteString("\t\t// Cluster mode: extend models use RPC-backed DataLoaders\n")
		b.WriteString("\t\trpcClients := make(map[string]*rpc.Client)\n")
		for _, m := range modules {
			envKey := strings.ToUpper(m.name) + "_SERVICE_ADDR"
			defaultAddr := m.name + ":9000"
			fmt.Fprintf(b, "\t\trpcClients[%q] = rpc.NewNamedClient(%q, env.GetOrDefault(%q, %q), gw.Router.Schema)\n",
				m.name, m.name, envKey, defaultAddr)
		}
		for _, m := range modules {
			if !m.hasLoaders {
				continue
			}
			if m.hasExtend {
				// Module with cross-module extends: use RPC-backed loaders
				fmt.Fprintf(b, "\t\t%sApp.SetLoaders(%s_luxo.NewRemoteLoaders(%sApp, rpcClients, gw.Router.Schema, dlCfg))\n", m.name, m.name, m.name)
			} else {
				// Module with only same-module relations: use local DB
				fmt.Fprintf(b, "\t\t%sApp.SetLoaders(%s_luxo.NewDefaultLoaders(%sApp, dlCfg))\n", m.name, m.name, m.name)
			}
		}
		b.WriteString("\t} else {\n")
		b.WriteString("\t\t// Embedded mode: all DataLoaders use local DB\n")
		embedded.writeWiring(b, modules)
		b.WriteString("\t}\n")
	} else {
		for _, m := range modules {
			if m.hasLoaders {
				fmt.Fprintf(b, "\t%sApp.SetLoaders(%s_luxo.NewDefaultLoaders(%sApp, dlCfg))\n", m.name, m.name, m.name)
			}
		}
	}

	b.WriteString("\n")
}

func modulesNeedLoaders(modules []moduleInfo) bool {
	for _, module := range modules {
		if module.hasLoaders {
			return true
		}
	}
	return false
}

func writeEventBusWiring(b *bytes.Buffer, modules []moduleInfo, backend string) {
	writeSelectedEventBus(b, backend)

	for _, m := range modules {
		if m.hasEvents || m.emitsEvents {
			fmt.Fprintf(b, "\t%sApp.EventBus = eventBus\n", m.name)
		}
		if m.hasEvents {
			writeEventRegistration(b, m.name, m.name+"App")
		}
	}
	b.WriteString("\n")
}

func writeQueueWiring(b *bytes.Buffer, modules []moduleInfo, backend string) {
	writeSelectedQueue(b, backend)
	if !backendEnabled(backend) {
		return
	}

	for _, m := range modules {
		fmt.Fprintf(b, "\t%sApp.Queue = taskQueue\n", m.name)
	}
	b.WriteString("\n")
}

// Backend initialization failures must terminate startup, never change backends.
func writeBackendInitialization(b *bytes.Buffer, variable, constructor string) {
	fmt.Fprintf(b, "\t%s, err := %s\n", variable, constructor)
	b.WriteString("\tentrypoint.ExitOnError(\"fatal: initialize messaging:\", err)\n")
}

func writeEventRegistration(b *bytes.Buffer, module, app string) {
	writeStartupRegistration(b, "events", fmt.Sprintf("%s_luxo.RegisterEvents(eventBus, %s)", module, app))
}

func writeStreamRegistration(b *bytes.Buffer, module, resolver string) {
	writeStartupRegistration(b, "streams", fmt.Sprintf("%s_luxo.RegisterStreams(gw.Router, eventBus, %s)", module, resolver))
}

func writeStartupRegistration(b io.StringWriter, kind, call string) {
	b.WriteString("\tentrypoint.ExitOnError(\"fatal: register ")
	b.WriteString(kind)
	b.WriteString(":\", ")
	b.WriteString(call)
	b.WriteString(")\n")
}

const entryDotEnvLoad = "\tentrypoint.ExitOnError(\"fatal: load .env:\", env.LoadOptional(\".env\"))\n\n"
const entryStartupImport = "\t\"github.com/light-speak/luxo/pkg/lux/entrypoint\"\n"

// ModuleEntryDirectory returns the slash-separated directory for a cluster entry.
func ModuleEntryDirectory(name string) string {
	// Reserve lucis/app and lucis/gateway for the system entries across filesystems.
	if strings.EqualFold(name, "app") || strings.EqualFold(name, "gateway") {
		return path.Join("lucis", "modules", name)
	}
	return path.Join("lucis", name)
}

// emitModuleEntryFiles maps each module name to its cluster entry source.
func emitModuleEntryFiles(result *semantic.Result, allModules []moduleInfo, modulePath string, backends EntryBackends) (map[string][]byte, error) {
	if len(allModules) == 0 {
		return nil, nil
	}

	entries := make(map[string][]byte, len(allModules))
	for _, target := range allModules {
		image, err := backends.rpc.image([]moduleInfo{target}, false)
		if err != nil {
			return nil, err
		}
		src := generateSingleModuleEntry(target, allModules, result, modulePath, backends, image)
		if src != nil {
			entries[target.name] = src
		}
	}
	return entries, nil
}

// GenerateModuleEntryFilesChecked generates and validates every cluster entry point.
func GenerateModuleEntryFilesChecked(result *semantic.Result, modulePath string, options ...EntryBackends) (map[string][]byte, error) {
	result, err := prepareEntryCompilation(result)
	if err != nil {
		return nil, err
	}
	backends, err := entryBackendSelection(options)
	if err != nil {
		return nil, err
	}
	modules, err := backends.validatedModules(result)
	if err != nil {
		return nil, err
	}
	if err := backends.rpc.validateLoaders(modules); err != nil {
		return nil, err
	}
	entries, err := emitModuleEntryFiles(result, modules, modulePath, backends)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	unicodeExports := needsUnicodeGoExports(result)
	for name, source := range entries {
		formatted, err := formatGeneratedWithIdentifiers(source, unicodeExports)
		if err != nil {
			return nil, fmt.Errorf("format module entry %s: %w", name, err)
		}
		entries[name] = formatted
	}
	return entries, nil
}

// generateSingleModuleEntry generates a standalone entry point for one module.
// Imports only this module. Cross-module DataLoaders use RPC clients.
func generateSingleModuleEntry(target moduleInfo, allModules []moduleInfo, result *semantic.Result, modulePath string, backends EntryBackends, image string) []byte {
	var b bytes.Buffer
	growModuleEntry(&b, target.hasDatabase, len(image))
	b.WriteString("// Code generated by luxo. DO NOT EDIT.\n")
	fmt.Fprintf(&b, "// Source: %s/main.gen.go (cluster entry for %s module)\n\n", target.name, target.name)
	b.WriteString("package main\n\n")
	router := backends.router(target.hasCache, target.hasRateLimit)
	writeSingleModuleEntryImports(&b, target, modulePath, backends, router)

	b.WriteString("var Version = \"dev\"\n\n")

	b.WriteString("func main() {\n")
	dependencies := backends.rpc.writeLoaderMethods(&b, target, allModules)
	writeContractExport(&b, []moduleInfo{target}, rpcService, dependencies, image)
	b.WriteString("\tctx := context.Background()\n\n")
	b.WriteString(entryDotEnvLoad)
	writeEncryptionPreflight(&b, target.hasFieldEncryption)

	router.writeRateLimit(&b)
	// Cluster mode: DB name = PROJECT_MODULE (e.g., wechat_user)
	if target.hasDatabase {
		fmt.Fprintf(&b, "\tif prefix := os.Getenv(\"DATABASE_PREFIX\"); prefix != \"\" {\n")
		fmt.Fprintf(&b, "\t\tos.Setenv(\"DATABASE_PREFIX\", prefix+\"_%s\")\n", target.name)
		fmt.Fprintf(&b, "\t}\n\n")

		writeAutoMigration(&b)
	}
	router.writeGateway(&b, target.name)
	fmt.Fprintf(&b, "\tgw.AddModule(%q)\n", target.name)
	if target.hasSchema {
		writeStartupRegistration(&b, "schema", fmt.Sprintf("%s_luxo.RegisterSchema(gw.Router.Schema)", target.name))
	}
	b.WriteString("\n")

	// Create app
	fmt.Fprintf(&b, "\tapp, err := %s_luxo.New(ctx)\n", target.name)
	fmt.Fprintf(&b, "\tentrypoint.ExitOnError(%q, err)\n", "fatal: "+target.name+":")
	b.WriteString("\tdefer app.Close()\n\n")
	if target.hasDatabase {
		b.WriteString("\tgw.SetRuntimeDependencyStatsProvider(app.DB)\n\n")
	}
	fmt.Fprintf(&b, "\t%s_resolver.Setup(app)\n\n", target.name)

	// DataLoader
	if target.hasLoaders {
		b.WriteString("\tdlCfg := dataloader.DefaultConfig()\n")
		if target.hasExtend {
			// Module with cross-module extends: use RPC-backed loaders
			b.WriteString("\trpcClients := make(map[string]*rpc.Client)\n")
			writeLoaderClients(&b, target, allModules)
			fmt.Fprintf(&b, "\tapp.SetLoaders(%s_luxo.NewRemoteLoaders(app, rpcClients, gw.Router.Schema, dlCfg))\n\n", target.name)
		} else {
			// Module with only same-module relations: use local DB
			fmt.Fprintf(&b, "\tapp.SetLoaders(%s_luxo.NewDefaultLoaders(app, dlCfg))\n\n", target.name)
		}
	}

	// Events
	if target.usesEventBus() {
		writeSelectedEventBus(&b, backends.Events)
		if target.hasEvents || target.emitsEvents {
			b.WriteString("\tapp.EventBus = eventBus\n")
		}
		if target.hasEvents {
			writeEventRegistration(&b, target.name, "app")
		}
		b.WriteString("\n")
	}

	// Queue
	writeSelectedQueue(&b, backends.Queue)
	if backendEnabled(backends.Queue) {
		b.WriteString("\tapp.Queue = taskQueue\n\n")
	}

	// Gateway + handlers
	// Same rationale as in the embedded entry: RegisterHandlers must follow
	// handler.gen.go's unary routes, including declarations without @crud.
	if target.hasCrud || target.hasUnaryAPIs {
		writeStartupRegistration(&b, "handlers", fmt.Sprintf("%s_luxo.RegisterHandlers(gw.Router, app)", target.name))
	}
	if target.hasStreams {
		resolver := "nil"
		if len(target.nativeStreams) > 0 {
			resolver = "app.Resolver"
		}
		writeStreamRegistration(&b, target.name, resolver)
	}
	if target.hasBatchRPC {
		writeStartupRegistration(&b, "batch loaders", fmt.Sprintf("%s_luxo.RegisterBatchLoaders(gw.Router, app)", target.name))
	}
	if target.hasRemoteLoad {
		writeStartupRegistration(&b, "remote loaders", fmt.Sprintf("%s_luxo.RegisterRemoteLoaders(gw.Router, app)", target.name))
	}
	if target.hasFederation {
		writeStartupRegistration(&b, "federation resolvers", fmt.Sprintf("%s_luxo.RegisterFederationResolvers(gw.Router, app)", target.name))
	}
	if target.hasServiceFns {
		writeStartupRegistration(&b, "service functions", fmt.Sprintf("%s_luxo.RegisterServiceFns(gw.Router, app)", target.name))
	}
	b.WriteString("\n")

	// RPC server (cluster mode — other services call us)
	writeRPCListener(&b)
	b.WriteByte('\n')

	// Keep module probes local. A peer gated on its own readiness may use
	// this service as a remote loader, making peer readiness cyclic.
	probes := entryReadiness{eventNATS: target.usesEventBus() && backends.Events == "nats", queueNATS: backends.Queue == "nats", rateLimitRedis: router.shared()}
	if target.hasDatabase {
		probes.database = "app.DB.CheckReady"
	}
	writeModuleReadinessServe(&b, probes)
	b.WriteString("}\n")

	return b.Bytes()
}

func writeModuleReadinessServe(b *bytes.Buffer, probes entryReadiness) {
	probes.writeQueueSelection(b)
	b.WriteString("\tentrypoint.ExitOnError(\"fatal:\", gw.ServeWithReadiness(Version, rpcServer.CheckReady")
	probes.writeArguments(b)
	b.WriteString("))\n")
}

func growModuleEntry(b *bytes.Buffer, database bool, imageSize int) {
	capacity := 2 << 10
	if database {
		capacity = 3 << 10
	}
	b.Grow(capacity + imageSize)
}

// emitGatewayEntry produces lucis/gateway/main.gen.go — a pure routing gateway.
// Routes API requests to the correct backend service via Luxo RPC.
// Owns the full schema for Binary↔JSON conversion. No handler code.
func emitGatewayEntry(result *semantic.Result, allModules []moduleInfo, modulePath string, backends EntryBackends, image string) []byte {
	if len(allModules) == 0 {
		return nil
	}
	anyStreams := gatewayHasStreams(allModules)
	routeOrder, routeMap := collectGatewayRoutes(result)
	hasUnaryRoutes := len(routeOrder) != 0
	var rateLimits map[string]gatewayRateLimit
	var b bytes.Buffer
	capacity := 2 << 10
	if hasUnaryRoutes {
		rateLimits = collectGatewayRateLimits(result)
		// The fixed forwarding helpers make up most of a routed gateway entry.
		capacity = 12 << 10
	}
	b.Grow(capacity + len(image))
	b.WriteString("// Code generated by luxo. DO NOT EDIT.\n")
	b.WriteString("// Source: gateway/main.gen.go (Luvia Gateway — API router)\n\n")
	b.WriteString("package main\n\n")
	router := backends.router(false, modulesNeedRateLimit(allModules))
	writeGatewayEntryImports(&b, allModules, modulePath, backends, router, hasUnaryRoutes, anyStreams, len(rateLimits) != 0)

	b.WriteString("var Version = \"dev\"\n\n")

	b.WriteString("func main() {\n")

	// Contract inspection and startup must see exactly the same service names.
	b.WriteString("\tstartup, err := rpc.PrepareGateway(os.Args, os.Stdout, \".env\", ")
	writeEntryStringLiteral(&b, image)
	b.WriteString(", map[string]string{\n")
	for _, m := range allModules {
		b.WriteString("\t\t")
		writeEntryStringLiteral(&b, m.name)
		b.WriteString(": ")
		writeEntryStringLiteral(&b, m.name+":9000")
		b.WriteString(",\n")
	}
	b.WriteString("\t}")
	writeEntrySchemaCallbacks(&b, allModules)
	b.WriteString(")\n\tentrypoint.ExitOnError(\"fatal:\", err)\n")
	b.WriteString("\trpcClients := startup.Clients\n\tif rpcClients == nil {\n\t\treturn\n\t}\n\n")

	// Gateway
	router.writeRateLimit(&b)
	router.writeGateway(&b, "")
	b.WriteByte('\n')
	if anyStreams {
		writeSelectedEventBus(&b, backends.Events)
		for _, module := range allModules {
			if module.hasStreams {
				writeStreamRegistration(&b, module.name, "nil")
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("\tentrypoint.ExitOnError(\"fatal:\", startup.RegisterSchema(gw.Router))\n\n")
	writeGatewayNativeStreamWiring(&b, allModules)

	if hasUnaryRoutes {
		writeGatewayUnaryRouting(&b, routeOrder, routeMap, rateLimits)
	}

	for _, m := range allModules {
		b.WriteString("\tgw.AddModule(")
		writeEntryStringLiteral(&b, m.name)
		b.WriteString(")\n")
	}
	b.WriteString("\n")

	b.WriteString("\tentrypoint.ExitOnError(\"fatal:\", gw.ServeWithReadiness(Version,\n")
	for _, module := range allModules {
		b.WriteString("\t\treadiness.ClientProbe(rpcClients[")
		writeEntryStringLiteral(&b, module.name)
		b.WriteString("]),\n")
	}
	if router.shared() {
		b.WriteString("\t\trateLimitStore.CheckReady,\n")
	}
	if anyStreams && backends.Events == "nats" {
		b.WriteString("\t\teventBus.CheckReady,\n")
	}
	b.WriteString("\t))\n")
	b.WriteString("}\n\n")

	if hasUnaryRoutes {
		writeGatewayProxy(&b)
	}
	writeGatewayRPCStreamProxy(&b, allModules)

	return b.Bytes()
}

func writeGatewayEntryImports(b *bytes.Buffer, allModules []moduleInfo, modulePath string, backends EntryBackends, router routerBackends, hasUnaryRoutes, anyStreams, hasRateLimits bool) {
	hasRPCForwarding := hasUnaryRoutes || gatewayHasNativeStreams(allModules)
	b.WriteString("import (\n")
	if hasUnaryRoutes {
		b.WriteString("\t\"bytes\"\n")
	}
	if hasRPCForwarding || router.shared() {
		b.WriteString("\t\"context\"\n")
	}
	if hasUnaryRoutes || anyStreams || router.shared() {
		b.WriteString("\t\"fmt\"\n")
	}
	b.WriteString("\t\"os\"\n")
	if hasUnaryRoutes {
		b.WriteString("\t\"sync\"\n")
	}
	if hasRateLimits {
		b.WriteString("\t\"time\"\n")
	}
	b.WriteByte('\n')

	for _, m := range allModules {
		if m.hasSchema || m.hasCrud || m.hasServiceFns {
			writeEntryModuleImport(b, m.name, modulePath, "luxo")
		}
	}

	router.writeImports(b, hasRPCForwarding)
	if hasUnaryRoutes {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/codec\"\n")
	}
	b.WriteString(entryStartupImport)
	if anyStreams || router.rateLimit != "" {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/env\"\n")
	}
	if anyStreams {
		writeEventBackendImport(b, backends.Events)
	}
	b.WriteString(entryLuviaImport)
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/rpc\"\n")
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/rpc/readiness\"\n")
	if hasUnaryRoutes {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/schema\"\n")
	}
	b.WriteString(")\n\n")
}

func writeGatewayUnaryRouting(b *bytes.Buffer, routeOrder []string, routeMap map[string]string, rateLimits map[string]gatewayRateLimit) {
	for _, name := range routeOrder {
		if limit, ok := rateLimits[name]; ok {
			writeStartupRegistration(b, "rate limit", fmt.Sprintf("gw.Router.RequireRateLimit(%q, %s, %s)", name, limit.max, limit.window))
		}
	}
	// Routing table (deduplicated)
	b.WriteString("\trouting := map[string]string{\n")
	for _, name := range routeOrder {
		fmt.Fprintf(b, "\t\t%q: %q,\n", name, routeMap[name])
	}
	b.WriteString("\t}\n")
	b.WriteString("\tfor apiName, moduleName := range routing {\n")
	b.WriteString("\t\tclient := rpcClients[moduleName]\n")
	b.WriteString("\t\tif client == nil {\n")
	b.WriteString("\t\t\tcontinue\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\thandler := proxyHandler(client, gw.Router.Schema, apiName, rpcClients)\n")
	b.WriteString("\t\tgw.Router.HandleForward(apiName, handler)\n")
	b.WriteString("\t}\n\n")
}

type gatewayRateLimit struct {
	max    string
	window string
}

func collectGatewayRateLimits(result *semantic.Result) map[string]gatewayRateLimit {
	var limits map[string]gatewayRateLimit
	for _, file := range result.Files {
		for _, api := range file.APIs {
			d := findDirective(api.Directives, "rateLimit")
			if d == nil || hasDirective(api.Directives, "stream") {
				continue
			}
			if limit, ok := rateLimitArgs(d); ok {
				if limits == nil {
					limits = make(map[string]gatewayRateLimit)
				}
				limits[api.Name] = limit
			}
		}
	}
	return limits
}

// GenerateGatewayEntryChecked generates and validates the routing gateway entry point.
func GenerateGatewayEntryChecked(result *semantic.Result, modulePath string, options ...EntryBackends) ([]byte, error) {
	result, err := prepareEntryCompilation(result)
	if err != nil {
		return nil, err
	}
	backends, err := entryBackendSelection(options)
	if err != nil {
		return nil, err
	}
	modules, err := backends.validatedModules(result)
	if err != nil {
		return nil, err
	}
	image, err := backends.rpc.image(modules, true)
	if err != nil {
		return nil, err
	}
	source := emitGatewayEntry(result, modules, modulePath, backends, image)
	if source == nil {
		return nil, nil
	}
	return formatGeneratedWithIdentifiers(source, needsUnicodeGoExports(result))
}

func writeGatewayNativeStreamWiring(b *bytes.Buffer, modules []moduleInfo) {
	for _, module := range modules {
		for _, apiName := range module.nativeStreams {
			fmt.Fprintf(b, "\tgw.Router.HandleRPCStreamForwarded(%q, rpcStreamProxy(rpcClients[%q], gw.Router, %q))\n", apiName, module.name, apiName)
		}
	}
	if gatewayHasNativeStreams(modules) {
		b.WriteString("\n")
	}
}

func writeGatewayRPCStreamProxy(b io.StringWriter, modules []moduleInfo) {
	if !gatewayHasNativeStreams(modules) {
		return
	}
	b.WriteString("\n\n// rpcStreamProxy bridges a client WebSocket subscription to its owning service.\n")
	b.WriteString("func rpcStreamProxy(client *rpc.Client, router *api.Router, apiName string) api.RPCStreamForwardPrepareFunc {\n")
	b.WriteString("\tapiMeta := router.Schema.APIs[apiName]\n")
	b.WriteString("\treturn func(ctx context.Context, req *api.Request, _ any) (api.PreparedRPCStreamSource, error) {\n")
	b.WriteString("\t\tif client == nil || apiMeta == nil { return api.PreparedRPCStreamSource{}, fmt.Errorf(\"gateway: missing stream service or API %s\", apiName) }\n")
	b.WriteString("\t\tsubscription, source, err := client.SubscribeForwardedStream(ctx, luvia.BearerToken(ctx), apiMeta.ID, req.WireFieldMask(), req.BinaryParams())\n")
	b.WriteString("\t\tif err != nil { return api.PreparedRPCStreamSource{}, err }\n")
	b.WriteString("\t\tsource.Run = func(ctx context.Context, stream *api.Stream) error {\n")
	b.WriteString("\t\t\treturn relayRPCStream(ctx, subscription, router, apiName, stream)\n\t\t}\n\t\treturn source, nil\n\t}\n}\n\n")
	b.WriteString("func relayRPCStream(ctx context.Context, subscription *rpc.Subscription, router *api.Router, apiName string, stream *api.Stream) error {\n")
	b.WriteString("\tfor {\n\t\tselect {\n\t\tcase data, ok := <-subscription.Messages():\n")
	b.WriteString("\t\t\tif !ok { return subscription.Err() }\n")
	b.WriteString("\t\t\tif !stream.Binary() {\n\t\t\t\tvar err error\n")
	b.WriteString("\t\t\t\tdata, err = router.StreamPayloadJSON(apiName, data)\n\t\t\t\tif err != nil { return err }\n\t\t\t}\n")
	b.WriteString("\t\t\tif err := stream.SendWait(data); err != nil { return err }\n")
	b.WriteString("\t\tcase <-ctx.Done():\n\t\t\treturn ctx.Err()\n\t\t}\n\t}\n}\n")
}

func gatewayHasNativeStreams(modules []moduleInfo) bool {
	for _, module := range modules {
		if len(module.nativeStreams) > 0 {
			return true
		}
	}
	return false
}

func gatewayHasStreams(modules []moduleInfo) bool {
	for _, module := range modules {
		if module.hasStreams {
			return true
		}
	}
	return false
}

func collectGatewayRoutes(result *semantic.Result) ([]string, map[string]string) {
	compiledAPIs := make(map[string]bool)
	for _, file := range result.Files {
		for _, api := range file.APIs {
			compiledAPIs[api.Name] = true
		}
	}

	routeMap := make(map[string]string)
	var routeOrder []string
	addRoute := func(name, module string) {
		if _, exists := routeMap[name]; !exists {
			routeOrder = append(routeOrder, name)
		}
		routeMap[name] = module
	}
	for _, file := range result.Files {
		collectGatewayFileRoutes(file, compiledAPIs, addRoute)
	}
	return routeOrder, routeMap
}

func collectGatewayFileRoutes(file *ast.File, compiledAPIs map[string]bool, addRoute func(string, string)) {
	moduleName := moduleNameFromFile(file.Name)
	for _, model := range file.Models {
		if !hasCrud(model) {
			continue
		}
		for _, operation := range crudOperations(model) {
			apiName := ast.CRUDAPIName(model.Name, operation)
			if !compiledAPIs[apiName] {
				addRoute(apiName, moduleName)
			}
		}
	}
	for _, api := range file.APIs {
		if !hasDirective(api.Directives, "stream") {
			addRoute(api.Name, moduleName)
		}
	}
}

func writeSingleModuleEntryImports(b *bytes.Buffer, target moduleInfo, modulePath string, backends EntryBackends, router routerBackends) {
	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	b.WriteString("\t\"fmt\"\n")
	b.WriteString("\t\"os\"\n\n")

	// Import only this module
	writeEntryModuleImport(b, target.name, modulePath, "luxo")
	writeEntryModuleImport(b, target.name, modulePath, "resolver")

	b.WriteString("\n")
	if target.hasLoaders {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/dataloader\"\n")
	}
	b.WriteString(entryStartupImport)
	router.writeImports(b, false)
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/env\"\n")
	if target.usesEventBus() {
		writeEventBackendImport(b, backends.Events)
	}
	b.WriteString(entryProtocolImports)
	writeEncryptionImport(b, target.hasFieldEncryption)
	if target.hasDatabase {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/pg/migrate\"\n")
	}
	writeQueueBackendImports(b, backends.Queue)
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/rpc\"\n")
	b.WriteString(")\n\n")

}
