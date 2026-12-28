# Deploy a Luxo application

Choose embedded mode with PostgreSQL for a small single-process app. Select clustered mode for independent services with a gateway. When using an optional adapter, declare its matching module, select it in build configuration, run `luxo gen`, and rebuild the service. A runtime endpoint configures a compiled adapter.

Apply reviewed migrations as a separate deployment step. In clustered mode, target the database for each module, which uses the configured prefix followed by `_<module>`. Provision those databases before starting the services. Inject credentials via the deployment's secret store and verify the target before applying a migration or deploying.

For CLI migrations, set `DATABASE_PREFIX` to the full database name. This only selects the connection. Each module image includes the entire migration directory. Where databases hold different sets of tables, disable startup migrations and use the matching `origin/`, `migrations/` and state snapshot for each database. Stop if the scopes differ.

## Docker Compose

Run `luxo deploy compose`. After applying migrations separately, set `AUTO_MIGRATE` to the string `"false"` in each database-backed service. Supply a separate override file, for example `compose.migrations.yaml` for the support desk module.

```yaml
services:
  support:
    environment:
      AUTO_MIGRATE: "false"
```

Use `docker compose -f docker-compose.yml -f compose.migrations.yaml config` and verify the resolved service environment. Provide the same file pair when deploying.

## Helm

Run `luxo deploy helm`. After applying migrations separately, set `database.autoMigrate` to the boolean `false` in a separate file such as `production.yaml`. The chart already writes `AUTO_MIGRATE` into each module's Pod template.

```yaml
database:
  autoMigrate: false
```

Use the same file when validating and deploying. Check for one `AUTO_MIGRATE` entry with value `"false"` in each rendered module.

```sh
helm lint --strict deploy/helm -f production.yaml
helm template luxo deploy/helm -f production.yaml
```

## Deployment checks

Review the resolved gateway settings, database connectivity and readiness dependencies. With `LUXO_API_TRANSPORT=auto`, the generated gateway requires Binary for public API traffic in `APP_ENV=production` and accepts both Binary and JSON in development. Existing deployments can explicitly set their supported policy. Verify which environment variables reach the gateway process.

After a real deployment, check `/health` for process liveness, `/ready` for dependency readiness, and a database-backed call. Rendering and live verification are separate results. Match the client's mode and endpoint to the deployed gateway.
