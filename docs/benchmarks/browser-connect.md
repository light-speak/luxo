# Five browser APIs in React and Vue

Headless Edge 158.0.4370.61 on Apple M4 Max, with PostgreSQL 16.14 and five backends in Colima Linux ARM64. Both legs of the same-origin proxy used HTTP/1.1. Luxo used the generated TypeScript SDK. Connect-Web used the generated Protobuf client with nested FieldMask paths. Gin and GraphQL used Fetch.

All 300 timed journeys and 900 HTTP exchanges passed verification. Each path loaded 100 rows, advanced to the remaining 28 and opened the same detail. The ten combinations ran in 30 position-balanced rounds. Each frontend uses one shared benchmark bundle containing both SDK clients, so the first-page results include the same bundle for every API on that frontend.

[Per-journey measurements and build receipts](4891d13-browser-connect.json) · [Reproduce the five-API run](../../benchmark/compare/README.md#postgresql-and-browser) · [Four-API baseline](https://github.com/light-speak/luxo/pull/278)

## Second animation frame

P50 / P95 / P99 in milliseconds from navigation or click. The second frame is a paint opportunity. P99 is the largest measured sample for each combination.

| Frontend | API | First page | Next page | Detail |
| --- | --- | ---: | ---: | ---: |
| React | Luxo Binary | 47.4 / 53.2 / 57.9 | 44.1 / 46.5 / 48.3 | 46.3 / 49.2 / 49.5 |
| React | Gin + GORM | 46.7 / 47.6 / 47.8 | 41.6 / 46.8 / 47.6 | 45.0 / 49.1 / 49.2 |
| React | Gin + Ent | 47.2 / 52.5 / 52.7 | 42.5 / 46.8 / 48.7 | 45.9 / 49.1 / 49.8 |
| React | gqlgen + pgx | 47.3 / 52.1 / 52.6 | 43.3 / 49.0 / 49.1 | 46.6 / 49.1 / 49.1 |
| React | Connect-Web + Connect-Go | 47.2 / 52.6 / 53.5 | 42.6 / 48.5 / 48.9 | 46.8 / 49.1 / 49.2 |
| Vue | Luxo Binary | 46.7 / 53.5 / 83.6 | 43.9 / 49.0 / 49.1 | 45.9 / 49.2 / 49.7 |
| Vue | Gin + GORM | 46.5 / 47.9 / 48.1 | 43.0 / 46.4 / 46.6 | 46.3 / 49.0 / 49.0 |
| Vue | Gin + Ent | 45.3 / 47.7 / 53.2 | 43.2 / 46.8 / 49.4 | 45.7 / 48.4 / 48.6 |
| Vue | gqlgen + pgx | 46.7 / 51.8 / 57.2 | 42.7 / 45.6 / 46.4 | 47.1 / 49.1 / 49.5 |
| Vue | Connect-Web + Connect-Go | 46.6 / 47.7 / 47.8 | 43.8 / 47.7 / 47.7 | 45.6 / 49.2 / 49.7 |

## First-page API and DOM timing

Timing columns are P95 in milliseconds. Body to ready includes decoding, normalization and browser scheduling. Body sizes are medians and exclude HTTP headers. The data includes P50, P95 and P99 for all three operations.

| Frontend | API | Request to body | Body to ready | API to ready | DOM commit | Request B | Response B |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| React | Luxo Binary | 2.30 | 0.70 | 3.40 | 24.00 | 25 | 2,249 |
| React | Gin + GORM | 3.00 | 0.60 | 4.00 | 22.70 | 99 | 5,548 |
| React | Gin + Ent | 2.90 | 1.10 | 3.80 | 24.50 | 99 | 5,548 |
| React | gqlgen + pgx | 4.50 | 0.40 | 5.20 | 24.00 | 254 | 5,562 |
| React | Connect-Web + Connect-Go | 2.10 | 0.70 | 3.30 | 22.60 | 39 | 2,507 |
| Vue | Luxo Binary | 3.10 | 1.30 | 5.10 | 22.20 | 25 | 2,249 |
| Vue | Gin + GORM | 2.60 | 0.40 | 3.40 | 20.90 | 99 | 5,548 |
| Vue | Gin + Ent | 2.60 | 0.40 | 3.50 | 21.30 | 99 | 5,548 |
| Vue | gqlgen + pgx | 4.50 | 0.50 | 5.40 | 24.40 | 254 | 5,562 |
| Vue | Connect-Web + Connect-Go | 2.30 | 0.70 | 3.50 | 20.80 | 39 | 2,507 |
