# Quick start

## Find a matching CLI

In an existing app, start from its `go.mod` and SDK lockfiles. Read [docs/reference.md](https://github.com/light-speak/luxo/blob/main/docs/reference.md) at that revision. For a published release with matching CLI, core and PostgreSQL module tags, install the CLI at that version. For example, the beta.1 installation coordinate is `go install github.com/light-speak/luxo/cmd/luxo@v1.0.0-beta.1` once those tags are available. Verify published coordinates before using them.

For an untagged build, check out the chosen commit of [light-speak/luxo](https://github.com/light-speak/luxo), use the Go version in its `go.mod`, then run the following in that checkout.

```sh
sh scripts/setup-modules.sh .
mkdir -p bin
go build -o bin/luxo ./cmd/luxo
luxo_src="$PWD"
export PATH="$luxo_src/bin:$PATH"
```

In the generated **test app**, bind the exact local source before running `go mod tidy` or starting the server. Keep the replacements in the local test app.

```sh
export GOWORK=off
go mod edit -replace="github.com/light-speak/luxo=${luxo_src}"
go mod edit -replace="github.com/light-speak/luxo/pkg/lux/pg=${luxo_src}/pkg/lux/pg"
```

## Run a new application

From a parent directory, initialize an app using a simple relative name, since Luxo also uses that name in the Go module path.

```sh
luxo init supportdesk
cd supportdesk
luxo add support
cp .env.example .env
```

Set `DATABASE_HOST`, `DATABASE_PORT`, `DATABASE_USER`, `DATABASE_PASSWORD`, `DATABASE_PREFIX` and `DATABASE_SSL` for an isolated PostgreSQL database. In embedded mode `DATABASE_PREFIX` is the database name. Use a pre-provisioned database and `AUTO_MIGRATE=false` for explicit migrations. In development with `AUTO_MIGRATE=true`, the app needs sufficient access to connect to the administrative `postgres` database, provision the app database if needed, and apply migrations at startup.

Edit `origin/support.luxo` and run the following after configuring the database. Keep the server running for the smoke check.

```sh
luxo gen
go mod tidy
luxo migrate diff initial
luxo migrate up --dry-run
```

Review the generated SQL and confirm the target database before applying it.

```sh
luxo migrate up
luxo migrate verify
luxo run
```

Confirm HTTP 200 at `/health` and then call a database-backed API. For a public local test API, `luxo call <api> key=value --select id,title` uses Binary and reads `luxo.schema.json` from the current directory. Use a generated SDK for authenticated or application-shaped checks.

## Authenticated example

Copy [support.luxo](../assets/supportdesk/support.luxo) into the scaffold's `origin/support.luxo` before generating. Set a unique local `JWT_SECRET`. The example shows registration, password verification and per-account ticket ownership. Run the [SDK smoke check](../assets/supportdesk/verify.mjs) against a dedicated test database. The seed creates two accounts and one ticket. Use the application's onboarding, input-validation, and abuse controls for a public deployment.

To run the SDK smoke check after starting the app, stage `luxo.schema.json` and `verify.mjs` in a separate TypeScript consumer. Set its `package.json` to `"type": "module"`. Use the matching `@luxojs/client`, `@luxojs/vite-plugin`, and their TypeScript and Vite peers. Read the versions and engine requirements from your chosen release. For beta.1 source testing, the reference toolchain is Node 26.9.0, pnpm 11.9.0, TypeScript 7.0.2 and Vite 7.3.2.

For tagged packages, install the chosen versions from the registry. Before publication, run `pnpm install --frozen-lockfile` and `pnpm build` first in the exact source checkout's `packages/client` and then in `packages/vite-plugin`. Run `pnpm pack` in both directories. Install those two archives and the TypeScript and Vite peers into the separate consumer. The beta.1 archive names are `luxojs-client-1.0.0-beta.1.tgz` and `luxojs-vite-plugin-1.0.0-beta.1.tgz`. Keep these local tarball paths out of the app's release manifests.

Save the generator from [API clients](clients.md#typescript) as `generate.mjs`. Set `LUXO_EXAMPLE_PASSWORD` to a unique, disposable test password in the consumer shell and use the same value for both phases. Run:

```sh
node generate.mjs
pnpm exec tsc --target ES2022 --module NodeNext --outDir dist generated/client.ts
mkdir -p .tmp
node verify.mjs http://127.0.0.1:8080/luvia seed .tmp/ticket.json
```

Next, add `priority: String = "normal"` inside the `Ticket` model. Stop the app, then run the following commands in the app root.

```sh
luxo gen
luxo migrate diff add_ticket_priority
luxo migrate up --dry-run
```

Review the second migration and confirm that it adds the new column with the intended default. Apply and restart.

```sh
luxo migrate up
luxo migrate verify
luxo run
```

Copy the updated `luxo.schema.json` into the consumer. Regenerate and recompile before running the second phase. The state file retains the ID and email, and the verifier signs in again using the test password from the environment.

```sh
node generate.mjs
pnpm exec tsc --target ES2022 --module NodeNext --outDir dist generated/client.ts
node verify.mjs http://127.0.0.1:8080/luvia verify-migration .tmp/ticket.json
```
