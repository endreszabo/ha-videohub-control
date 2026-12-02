# Prometheus metrics

Metrics are served at `GET /metrics` on `health.listen` (default
`[::]:8082`), and can be turned off with `health.metrics: false`. All names
start with `videohub_control_`. Hub and output gauges are read at scrape
time, so they are always current.

## Hubs and connections

| metric | type | labels |
|---|---|---|
| `hub_connected` | gauge | `videohub` |
| `hub_last_connected_timestamp_seconds` | gauge | `videohub` |
| `hub_info` | gauge (always 1) | `videohub`, `model`, `unique_id`, `protocol_version` |
| `hub_video_inputs`, `hub_video_outputs` | gauge | `videohub` |
| `connects_total` | counter | `videohub` |
| `disconnects_total` | counter | `videohub`: established connections that were lost |
| `command_reply_seconds` | histogram | `videohub`, `reply` (`ack`/`nak`) |

## Outputs

The labels are `videohub`, `output` (1-based number) and `label`. Only
exposed outputs are included.

| metric | type | description |
|---|---|---|
| `output_input` | gauge | 1-based input currently routed to the output |
| `output_routable` | gauge | 1 = HA may route the output |
| `output_route_allowed` | gauge | 1 = the current input is among the allowed sources (routable outputs only) |
| `output_lock` | gauge | 1 for the current `lock` (`unlocked`, `owned`, `locked`) |

## Commands and process

| metric | type | labels |
|---|---|---|
| `commands_total` | counter | `videohub`, `action`, `result` (`ok`, `refused`, `nak`, `error`) |
| `mqtt_connected` | gauge | |
| `build_info` | gauge | `version`, `goversion` |

Plus the standard Go and process collectors.

Example alert rules:

```yaml
groups:
  - name: videohub-control
    rules:
      - alert: VideohubDisconnected
        expr: videohub_control_hub_connected == 0
        for: 5m
      - alert: VideohubOutputOnUnexpectedSource
        expr: videohub_control_output_route_allowed == 0
        for: 10m
```
