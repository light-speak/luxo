# React and Vue request and rendering measurements

React 19.2.5 and Vue 3.4.3 ran on an Apple M4 Max with headless Edge 158.0.4370.61. The backends and PostgreSQL 16.14 ran in Colima Linux ARM64. An HTTP/1.1 same-origin proxy connected the browser to each backend. Luxo used the generated TypeScript SDK. The other three implementations used Fetch. [Core revision `4891d13`](https://github.com/light-speak/luxo/commit/4891d1395440098367a31d9ac6ad9584b1dc0b27) · [Data and provenance](4891d13-browser-phases.json)

Each combination ran 24 position-balanced journeys after one warmup journey. Each verified the first 100 rows, the 28 remaining rows, and the same detail record. All 192 timed journeys and 576 HTTP exchanges passed. The reported P99 is the largest sample for each combination.

## Time to the second animation frame

Values are P50 / P95 / P99 in milliseconds, measured from navigation or the click. The second animation frame is a paint opportunity.

| Frontend | API | First page | Next page | Detail |
| --- | --- | ---: | ---: | ---: |
| React | Luxo Binary | 42.6 / 47.1 / 47.8 | 41.5 / 48.4 / 49.1 | 43.5 / 47.6 / 49.0 |
| React | Gin + GORM | 41.1 / 46.0 / 47.4 | 44.2 / 49.2 / 49.5 | 45.1 / 47.5 / 47.7 |
| React | Gin + Ent | 44.1 / 46.7 / 47.5 | 41.8 / 48.9 / 49.2 | 43.6 / 48.6 / 49.8 |
| React | gqlgen + pgx | 44.8 / 53.4 / 54.0 | 44.8 / 48.3 / 49.4 | 44.8 / 48.8 / 48.9 |
| Vue | Luxo Binary | 44.2 / 46.1 / 46.8 | 40.4 / 47.4 / 48.8 | 41.7 / 46.5 / 48.0 |
| Vue | Gin + GORM | 39.9 / 46.7 / 47.4 | 44.3 / 49.1 / 49.2 | 44.9 / 47.1 / 47.7 |
| Vue | Gin + Ent | 43.0 / 46.0 / 47.5 | 42.5 / 48.7 / 49.0 | 44.0 / 47.7 / 47.8 |
| Vue | gqlgen + pgx | 44.2 / 47.4 / 47.6 | 44.8 / 49.2 / 49.4 | 45.8 / 48.0 / 49.2 |

## First page timing by phase

Values are P95 in milliseconds. Request to body includes transport and server work. Body to ready includes decoding, normalization and browser scheduling. DOM commit includes navigation, API work, and rendering. The machine-readable data contains all three percentiles for every phase, along with API body byte counts.

| Frontend | API | Request to body | Body to ready | API call to ready | DOM commit |
| --- | --- | ---: | ---: | ---: | ---: |
| React | Luxo Binary | 2.30 | 0.60 | 3.40 | 19.60 |
| React | Gin + GORM | 2.90 | 1.40 | 4.90 | 21.40 |
| React | Gin + Ent | 2.70 | 0.40 | 3.30 | 20.20 |
| React | gqlgen + pgx | 4.10 | 1.20 | 5.80 | 22.40 |
| Vue | Luxo Binary | 2.50 | 0.60 | 3.90 | 18.20 |
| Vue | Gin + GORM | 2.80 | 0.40 | 3.40 | 18.80 |
| Vue | Gin + Ent | 2.60 | 0.40 | 3.50 | 20.70 |
| Vue | gqlgen + pgx | 4.80 | 0.60 | 5.80 | 20.20 |

## Reproduce the run

Use the [recorded four-API runner](https://github.com/light-speak/luxo/tree/4e6d07c40bc3c736d5e6774c919269be39e53dc2/benchmark/compare) and set `edge` to the absolute executable path for Edge 158.0.4370.61. Run on an idle host with the pinned PostgreSQL image available. The recorded profile checks for Edge 158.0.4370.45, so pass the version override. The measurement records the actual Edge build.

```sh
baseline=.tmp/luxo-browser-phases-src
git fetch origin refs/pull/278/head
git worktree add --detach "$baseline" 4e6d07c40bc3c736d5e6774c919269be39e53dc2
(
  cd "$baseline"
  suite=benchmark/compare/run.py
  workspace=.tmp/luxo-browser-phases
  python3 "$suite" prepare "$workspace" --revision 4891d1395440098367a31d9ac6ad9584b1dc0b27
  python3 "$suite" build "$workspace" postgres
  python3 benchmark/compare/browser/run.py "$workspace" --edge "$edge" --rounds 24 --different-edge-version
  python3 "$suite" clean "$workspace"
)
```

`measurements-24.json` contains every timing and exchange. `report.json` contains the recomputed percentiles. Preserve both along with the source receipt and image hashes before removing the benchmark workspace.
