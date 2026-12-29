# Change a Luxo application

## Change the source

- Read the affected `origin/` declarations and callers first. Keep persisted models, public inputs and returned types distinct when the contracts differ. Use `@crud` when its generated operations match the intended API. Use explicit APIs for ownership, transitions and compound writes.
- Declare a model's primary key with `@id` or `@serial` before using positional `find` or `load`, key-based CRUD, or instance writes. A field called `id` needs the same declaration. Inferred deletes need a `By` condition or a scope with a restrictive filter or positive limit. Automatic CRUD deletes use the primary key. Use an explicit API body if an unbounded delete is intentional.
- When declaring an explicit relation, write `@by(localField -> targetField)`. For example, `author: User @by(authorId -> id)` joins the declaring model’s `authorId` to `User.id`.
- To project an existing link table, declare `teams: [Team] @via(memberships.team)`. Follow a public list then a public single relation in the same module. Keep the link model when returning link attributes. Expect duplicate entries for duplicate links and omit missing targets.
- Write Boolean guards as `if !allowed { throw error.Forbidden }` with a declared error. Reserve `?:` for nulls and parenthesize it when mixing it with logical or comparison operators.
- Declare `@auth` on the model for generated CRUD. Beta.3 rejects `@auth` on a bodyless declaration that reuses an automatic CRUD handler. For an operation-specific policy, provide an explicit API implementation, declare `@auth` there and filter against the verified identity, such as `my.id`. A name-derived API with its own generated query handler can declare its own `@auth`. Check ownership in the query or write scope. Treat `$select` as response projection. For password-bearing models, use the existing hidden and hashing patterns and verify credentials on the server.
- On versions with automatic query projection, use `.first()`, `.all()` or a `find` method for ordinary reads. Use `Model.where()` to start a reusable builder and `groupBy { ... }.select { ... }` for grouped results. The compiler includes columns needed by backend logic even when the client omits them from `$select`.
- Reuse the app's `@native` declarations and resolver registration pattern when Go is needed. Check the generated signatures and preserve typed parameters, result types and error propagation.
- Use the exact types at each boundary. For example, `Int` is signed 64-bit, TypeScript represents it as `bigint`, and PostgreSQL storage has its own limits for time and numeric types. For an unfamiliar directive or syntax, use a matching compiler fixture or the reference at the app revision.

The [support desk fixture](../assets/supportdesk/support.luxo) shows a generated account token, a typed credential error, a hidden password and a query scoped to the authenticated account.

## Trace a backend change

If `luxo context --help` lists `--behavior`, use `luxo context --behavior` with an entry or field ID such as `api:shop/listOrders` or `field:shop/Order.status`. For a field, follow `behavior.entries[].id` and `uses` to the relevant source locations. Run a second query with `--from <known-good-revision>` to compare with a baseline. Check `behavior.incomplete`, `behavior.unresolvedEntries` and `storage[].unknown`. For an `unknown` step whose `value` is `"native"`, read the Go implementation. Open any requirements linked from the optional root `luxo.contracts.json`, run the associated tests and verify runtime effects separately.

## Run an application test

If the installed CLI lists `luxo test`, run `luxo test TestName --json` from the application module for an exact top-level Go test. To check several tests at once, pass their names in a single command, such as `luxo test TestCreate TestCancel --json`. Use `--gen` only when the task calls for regenerating files. Omit all names for the module suite. Read the exit code, `status` and package-qualified test names. Treat missing, skipped or incomplete results as unverified. Report the selected scope separately from a full run. `luxo changes tests` only plans a comparison.

## Keep data and compatibility

Run `luxo lint --json` and `luxo context <name>` with the project compiler. Use `luxo gen --check` to verify generated files. With two generated v3 application snapshots, `luxo changes --base-dir <base> --target-dir <target>` prints a JSON report. Read `unknowns` and check `implementation` for hand-written code changes even if there is no `behavior` item. If contract references are invalid, check the IDs in the affected snapshot's `luxo.contracts.json` before relying on `affected`. Confirm the actual deployment separately.

Beta.2 can store `@encrypt` fields in plaintext. With the updated generator, use `@encrypt` on stored `String` or `String?` only and `@hidden` to exclude values from responses. Keep recoverable keys outside the repository. For existing data, stop writers and follow the matching reference's offline `luxo migrate encrypt` procedure before restarting. Never auto-apply a conversion.

For a unique combination such as one membership per account and team, use `model Membership @unique(fields: [accountId, teamId])` with required columns. Separate field-level `@unique` declarations would restrict each column independently. An ordinary `@index` still allows duplicates. Check existing duplicates and soft-deleted rows before upgrading. Never discard conflicting rows automatically.

1. Generate with `luxo gen`. Review the source and `luxo.lock` diff for API, parameter and field identities, nullability, and externally visible type changes. Treat a breaking-change diagnostic as a contract decision. Use `--allow-breaking` only for an explicitly accepted contract change with a client update plan.
2. Generate a **new** numbered migration with `luxo migrate diff <name>`. Review data effects, defaults, backfills and constraints. Use a separate file for a statement that requires execution outside a transaction, such as `CREATE INDEX CONCURRENTLY`.
3. Confirm the selected database and run `luxo migrate up --dry-run`. Apply and verify against a safe copy of existing data before deploying. Use `luxo migrate verify` to check schema and pending migrations supported by that version, and exercise queries to verify domain invariants.
4. If an existing migration is blocked, inspect `luxo migrate status` and `luxo migrate reconcile` to identify the recorded attempt. Match recovery to observed database state and follow the exact commands in the versioned CLI documentation.
5. Regenerate affected clients from the resulting `luxo.schema.json`. Test a real old-client flow when compatibility is required, and test the new behavior using the generated SDK. For permissions, cover a missing identity and a valid identity that lacks access.
