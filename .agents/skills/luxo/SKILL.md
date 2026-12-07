---
name: luxo
description: Build or change a Luxo application from a .luxo schema. Use for Luxo models, APIs, PostgreSQL migrations, generated SDKs, and Compose or Helm deployment files.
---

# Build with Luxo

Find the application root by locating `origin/` and `go.mod`. Read its instructions, pinned Luxo versions, `luxo.lock`, and the affected `.luxo` declarations. Use matching CLI, Go modules, and SDK code generation. Use the documentation at that revision. For an untagged candidate use an exact source checkout and temporary local module replacements. [Source setup and first run](references/quick-start.md)

## Choose the workflow

| User task | Read next |
| --- | --- |
| Start a backend or reproduce a clean install | [Quick start](references/quick-start.md) |
| Add or change models, APIs, permissions, or PostgreSQL schema | [Application changes](references/application.md) |
| Generate a client or investigate an API, field selection, or encoding | [API clients](references/clients.md) |
| Generate deploy files, set transport policy, or check readiness | [Deployment](references/deployment.md) |

## Implement and verify

1. Edit declarations and .luxo logic in `origin/`. Put Go implementations of `@native` in the module's resolver package and register them in its existing `Setup`. Use existing source patterns for query, auth, and type syntax. Regenerate the Go sources, SDK schema, and client from those inputs.
2. Protect the existing API and database. Review the `luxo.lock` diff for API, parameter and field ID changes. Preserve existing numbered migrations. For a database change, review the new migration SQL and apply it first to a disposable database or an authorized test database.
3. Run `luxo gen`, resolve imports with `go mod tidy` when needed, then build. Verify a read or write through the real gateway. When a change affects permissions, exercise both the authorized and denied calls. For SDK or field-selection changes, verify using the generated client.
4. Report the files changed, commands actually run and results. Make the failing stage clear if a required tool, package, or test service is unavailable.

For a new app, start with one embedded Go process and PostgreSQL. Prefer explicit typed field selection while developing the client. Add adapters or cluster mode when the application's deployment calls for them. Use the [support desk fixture](references/quick-start.md#authenticated-example) to verify authentication, ownership, field selection, and a follow-up migration.

When scaffolding a new app, adapt the [project AGENTS.md template](assets/AGENTS.md) to its actual layout. In an existing app, follow its `AGENTS.md` and add missing Luxo guidance only if the user asks to document the project.
