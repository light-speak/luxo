# Quick start

## Find a matching CLI

In an existing app, start from its `go.mod` and SDK lockfiles. Read `docs/reference.md` in the core repository at the app's pinned tag or commit. Keep the Beta.2 CLI and SDKs for a Beta.2 project until its [upgrade](https://github.com/light-speak/luxo/blob/main/docs/releases/1.0.0-beta.3.md#upgrade-from-beta2).

Once matching Beta.3 tags are available for the CLI, core and PostgreSQL modules, install the CLI in a POSIX shell. Put Go's install directory first for this session and confirm `luxo --version` reports `1.0.0-beta.3` before generating files.

```sh
go install github.com/light-speak/luxo/cmd/luxo@v1.0.0-beta.3
luxo_bin="$(go env GOBIN)"
if [ -z "$luxo_bin" ]; then
  gopath="$(go env GOPATH)"
  luxo_bin="${gopath%%:*}/bin"
fi
export PATH="$luxo_bin:$PATH"
luxo --version
```

For an untagged build, check out the chosen commit of [light-speak/luxo](https://github.com/light-speak/luxo), use the Go version in its `go.mod`, then run the following in that checkout.

```sh
sh scripts/setup-modules.sh .
mkdir -p bin
GOWORK="$PWD/go.work" go build -o bin/luxo ./cmd/luxo
luxo_src="$PWD"
export PATH="$luxo_src/bin:$PATH"
```

## Run a new application

From a parent directory, initialize an app using a simple relative name, since Luxo also uses that name in the Go module path.

```sh
luxo init supportdesk
cd supportdesk
luxo add support
cp .env.example .env
```

If you built the CLI from untagged source, run these commands now, inside the generated **test app**. Keep the replacements in that local app.

```sh
export GOWORK=off
go mod edit -replace="github.com/light-speak/luxo=${luxo_src}"
go mod edit -replace="github.com/light-speak/luxo/pkg/lux/pg=${luxo_src}/pkg/lux/pg"
```

Create an isolated PostgreSQL database first. In `.env` set `DATABASE_HOST`, `DATABASE_PORT`, `DATABASE_USER`, `DATABASE_PASSWORD`, `DATABASE_PREFIX` and `DATABASE_SSL`. In embedded mode, use the database name as `DATABASE_PREFIX`. Set `AUTO_MIGRATE=false` for the explicit migration steps below. Even `luxo migrate up --dry-run` connects to the target database, before `luxo run` can create it.

For the authenticated example, copy [support.luxo](../assets/supportdesk/support.luxo) to `origin/support.luxo` and set a unique local `JWT_SECRET` in `.env` before generating and starting the app. For your own app, edit `origin/support.luxo` for its API. When changing the example or its secret after a previous start, regenerate as needed and restart the app.

Run the following after configuring the database. Keep the server running for the smoke check.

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

Complete the setup above with the support desk fixture and `JWT_SECRET` before proceeding. Run the [SDK smoke check](../assets/supportdesk/verify.mjs) against the running app and its dedicated test database. The seed creates two accounts and one ticket. Use the application's onboarding, input-validation, and abuse controls for a public deployment.

To run the SDK smoke check after starting the app, stage `luxo.schema.json` and `verify.mjs` in a separate TypeScript consumer. Set its `package.json` to `"type": "module"`. Use the matching `@luxojs/client`, `@luxojs/vite-plugin`, and their TypeScript and Vite peers. Read the versions and engine requirements from your chosen release. For Beta.3 source testing, the reference toolchain is Node 26.9.0, pnpm 11.9.0, TypeScript 7.0.2 and Vite 7.3.2.

For tagged packages, install the chosen versions from the registry. Before publication, run `pnpm install --frozen-lockfile` and `pnpm build` first in the exact source checkout's `packages/client` and then in `packages/vite-plugin`. Run `pnpm pack` in both directories. Install those two archives and the TypeScript and Vite peers into the separate consumer. The Beta.3 archive names are `luxojs-client-1.0.0-beta.3.tgz` and `luxojs-vite-plugin-1.0.0-beta.3.tgz`. Keep these local tarball paths out of the app's release manifests.

For the pinned Beta.3 example, put both archives in the consumer directory and run the following. Vite 7 pulls in esbuild, whose postinstall script pnpm 11 requires the consumer to approve. This command permits only `esbuild@0.27.7` and records the approval in the consumer's `pnpm-workspace.yaml`.

```sh
pnpm add --save-exact --allow-build=esbuild@0.27.7 \
  ./luxojs-client-1.0.0-beta.3.tgz ./luxojs-vite-plugin-1.0.0-beta.3.tgz \
  typescript@7.0.2 vite@7.3.2
```

For a different SDK or Vite version, review any blocked dependency reported by pnpm and approve the exact build your project needs. [pnpm build settings](https://pnpm.io/settings#allowbuilds)

Save the generator from [API clients](clients.md#typescript) as `generate.mjs`. Set `LUXO_EXAMPLE_PASSWORD` in the consumer shell to a unique, disposable test password with at least eight Unicode code points and at most 72 UTF-8 bytes. Use the same password for both phases. Choose a fresh state file path for every seed and pass that path again during the migration check.

```sh
node generate.mjs
pnpm exec tsc --ignoreConfig --target ES2022 --module NodeNext --outDir dist generated/client.ts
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
pnpm exec tsc --ignoreConfig --target ES2022 --module NodeNext --outDir dist generated/client.ts
node verify.mjs http://127.0.0.1:8080/luvia verify-migration .tmp/ticket.json
```
