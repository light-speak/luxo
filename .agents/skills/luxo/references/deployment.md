# Deploy a Luxo application

Choose embedded mode with PostgreSQL for a small single-process app. Select clustered mode for independent services with a gateway. When using an optional adapter, declare its matching module, select it in build configuration, run `luxo gen`, and rebuild the service. A runtime endpoint configures a compiled adapter.

Apply reviewed migrations as a separate deployment step. In clustered mode, target the database for each module, which uses the configured prefix followed by `_<module>`. Provision those databases before starting the services. Inject credentials via the deployment's secret store and verify the target before applying a migration or deploying.

After applying migrations separately, set `AUTO_MIGRATE` to the string `"false"` in the environment of each database-backed application service. A scaffold `.env` supplies values for Compose interpolation. Pass the variable explicitly through a maintained override file, for example `compose.migrations.yaml` for the support desk module.

```yaml
services:
  support:
    environment:
      AUTO_MIGRATE: "false"
```

Use `docker compose -f docker-compose.yml -f compose.migrations.yaml config` and verify the resolved service environment. Provide the same file pair when deploying.

For Helm, add this item to each database-backed module container's `env` list through a maintained chart patch or Helm post-renderer. Render with that same patch or post-renderer and verify the setting in the module's Pod template.

```yaml
- name: AUTO_MIGRATE
  value: "false"
```

For a project using generated artifacts, run the requested generator and validate the rendered configuration from the project root.

```sh
luxo deploy compose
docker compose config --quiet
```

```sh
luxo deploy helm
helm lint --strict deploy/helm
helm template luxo deploy/helm
```

Review the resolved gateway settings, database connectivity and readiness dependencies. With `LUXO_API_TRANSPORT=auto`, the generated gateway requires Binary for public API traffic in `APP_ENV=production` and accepts both Binary and JSON in development. Existing deployments can explicitly set their supported policy. Verify which environment variables reach the gateway process.

After a real deployment, check `/health` for process liveness, `/ready` for dependency readiness, and a database-backed call. Rendering and live verification are separate results. Match the client's mode and endpoint to the deployed gateway.
