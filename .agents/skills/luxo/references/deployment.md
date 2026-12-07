# Deploy a Luxo application

Choose embedded mode with PostgreSQL for a small single-process app. Select clustered mode for independent services with a gateway. When using an optional adapter, declare its matching module, select it in build configuration, run `luxo gen`, and rebuild the service. A runtime endpoint configures a compiled adapter.

Apply reviewed migrations as a separate deployment step. Provision the target databases and use `AUTO_MIGRATE=false` on long-running application processes when migrations run separately. Inject real credentials via the deployment's secret store. Verify the correct environment and apply path before executing deployment or migration commands against a user's shared system.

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
