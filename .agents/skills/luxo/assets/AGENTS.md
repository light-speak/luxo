# Luxo application

Luxo compiles the `.luxo` declarations in `origin/` into typed Go APIs, PostgreSQL access, and the schema used to generate clients.

## Architecture

- The embedded Go entry point in `lucis/app/` runs the gateway and application modules in one process.
- Keep application schema and business logic in `origin/`. Go implementations of `@native` operations live in `service/<module>/resolver/` and are wired through the existing `Setup` function.
- PostgreSQL schema changes are tracked in numbered files under `migrations/`. `luxo.lock` tracks API, parameter, and field identities.
- The generated TypeScript, Dart, Kotlin, or Swift client uses the schema snapshot in `luxo.schema.json` if this application has an SDK consumer.

## Generate and verify

1. Use the Luxo CLI and runtime versions pinned by this project. Use the `luxo` Agent Skill if available.
2. Edit the declarations or handwritten Go, then run `luxo gen` from the project root. Treat `*.gen.go`, `luxo.schema.json`, and generated SDK files as generator outputs. Review the `luxo.lock` changes.
3. For database changes, generate and review a new migration, preserve previously applied SQL, and verify it on a test database.
4. Run `go mod tidy` when generated imports or module requirements change. Run the relevant tests and verify a database-backed call through the gateway. Regenerate and test the affected SDK from the same schema.
