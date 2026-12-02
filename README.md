# videohub-control

Home Assistant companion for **Blackmagic Design Videohub** routers. It shows
which source feeds every output, and lets Home Assistant re-route the outputs
you choose, **but only to the sources you allow for each output**:

- **One HA device per output.** You can put it in an Area (output 1 → living
  room) and use it in dashboards, scenes and voice assistants.
- **A `select` per routable output** whose options are exactly the allowed
  inputs. Choosing one routes the output.
- **A read-only "Current source" sensor** that always tells the truth, even
  when the output is routed (e.g. from the front panel) to an input that
  isn't in the allowed list.
- **Real time.** The Videohub pushes every change to its clients, so panel and
  software routes show up in HA immediately. No polling is involved.

It speaks the Videohub Ethernet Protocol (TCP 9990), which every Videohub
model and Blackmagic Videohub Control software use. Like
[mikrotik-port-control](https://github.com/endreszabo/mikrotik-port-control),
it is IPv6-first. Configuration comes from YAML and/or `VHC_*` environment
variables, state goes to Home Assistant through MQTT discovery, both
connections reconnect on their own, logging uses zorplogger or JSON, and the
container has a Docker healthcheck and exposes Prometheus metrics.

## How outputs look in Home Assistant

| entity | kind | present on |
|---|---|---|
| `binary_sensor.<hub>_connected` | read-only, *connectivity*, on the hub device | every hub |
| `sensor.<hub>_output_<n>_…_current_source` | read-only: the current input's label. Attributes: `input`, `input_label`, `allowed`, `lock`, `output_label` | every exposed output |
| `select.<hub>_output_<n>_…_source` | **control**: options are the allowed inputs only | outputs with `sources:` |

If the output is currently fed by an input that isn't allowed, the select
shows *unknown* and the sensor shows the real input. If another client
locks the output, the select becomes *unavailable* (`lock_aware`).

Route the living room TV to the Apple TV:

```yaml
action: select.select_option
target: {entity_id: select.studio_output_1_living_room_tv_source}
data: {option: Apple TV}
```

More examples are in [docs/home-assistant.md](docs/home-assistant.md).

## Allowed sources per output

```yaml
videohubs:
  - name: studio
    host: 2001:db8:0:10::20
    source_groups:
      cameras: ["1-4"]
      players: [10, 11]
    outputs:
      - {output: 1, label: Living room TV, sources: ["@cameras", "@players", 7]}
      - {output: 2, sources: all}
      - {output: 5}                    # monitoring only
      - {output: 6, hidden: true}
```

Numbers are 1-based, as on the front panel. `sources` accepts numbers,
`"a-b"` ranges, `"@group"` references and `all`. `-check-config` prints the
resolved list for every output.

## Safety

- **Routing is opt-in per output.** Outputs without `sources:` get only the
  read-only sensor. The service *enforces* the allowed list itself: a command
  for an input outside it is refused even if someone publishes it to MQTT by
  hand.
- **Retained command messages are ignored.** A broker restart or a stray
  retained message can't replay a route.
- **Output locks are respected.** Commands for outputs locked by another
  client are refused before they reach the hub. The hub would NAK them anyway.
- Every applied, refused, NAKed or failed command is logged with its output
  and payload, and counted in metrics. After a failure, the real state is
  republished, so HA never keeps showing a route that didn't happen.
- The protocol has no authentication. Keep the Videohub on a trusted network.

## Quick start

1. Configure:
   ```sh
   cp examples/config.yaml config.yaml && $EDITOR config.yaml
   ```
2. Check what the hub reports and what would be published. This is
   read-only and sends no commands:
   ```sh
   docker compose run --rm videohub-control probe
   ```
3. Run:
   ```sh
   docker compose up -d --build
   curl -s 'http://[::1]:8082/status'
   ```

## Endpoints and commands

| | |
|---|---|
| `GET /healthz` / `GET /readyz` | liveness (503 while MQTT is down) / readiness (a hub is connected) |
| `GET /status` | JSON: every hub and output as published |
| `GET /metrics` | Prometheus ([docs/metrics.md](docs/metrics.md)) |
| `videohub-control probe [-hub name]` | dump the raw prelude and the outputs as they would be published (read-only) |
| `videohub-control -check-config` | validate and print the config (secrets masked) and the resolved routing permissions |
| `videohub-control healthcheck` | Docker `HEALTHCHECK` probe |

The health port defaults to 8082, so the container can share host networking
with mikrotik-presence-sensor (8080) and mikrotik-port-control (8081).

## Development

```sh
make test race vet
make test-broker BROKER=tcp://[::1]:1883   # MQTT + end-to-end test against a fake Videohub
```

`internal/videohub/vhtest` is an in-process fake Videohub, used by the tests.

Images are built for `linux/amd64` by default, from any build host. Go
cross-compiles natively, so no emulation is involved:

```sh
make docker                                       # load ghcr.io/endreszabo/videohub-control:<version> locally
make docker-push                                  # build and push :<version> and :latest
make docker-push PLATFORM=linux/amd64,linux/arm64 # multi-arch manifest
```

`docker compose` builds for `linux/amd64` as well; set `PLATFORM` to override.

## Documentation

- [Configuration reference](docs/configuration.md)
- [Home Assistant](docs/home-assistant.md): entities, topics, automations
- [Prometheus metrics](docs/metrics.md)
