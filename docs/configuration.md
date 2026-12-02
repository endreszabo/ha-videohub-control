# Configuration reference

Configuration comes from three layers, and later layers win: built-in
defaults, then the YAML file (`-config` or `VHC_CONFIG_FILE`), then `VHC_*`
environment variables. The variable name is the uppercased YAML path joined
with `_`. List items take an index, including nested lists:
`videohubs[0].outputs[3].sources` → `VHC_VIDEOHUBS_0_OUTPUTS_3_SOURCES=1-4,7`.
Unknown YAML keys are rejected. `-check-config` prints the effective
configuration with secrets masked, followed by the resolved routing
permissions of every listed output.

## `log`, `health`, `mqtt`

| key | env | default | description |
|---|---|---|---|
| `log.format` | `VHC_LOG_FORMAT` | `zorp` | `zorp` or `json` |
| `log.level` | `VHC_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`; `debug` also logs every pushed change |
| `health.listen` | `VHC_HEALTH_LISTEN` | `[::]:8082` | `/healthz`, `/readyz`, `/status`, `/metrics` |
| `health.require_mqtt` | `VHC_HEALTH_REQUIRE_MQTT` | `true` | `/healthz` returns 503 while the broker is down |
| `health.metrics` | `VHC_HEALTH_METRICS` | `true` | serve `/metrics` |
| `mqtt.broker` | `VHC_MQTT_BROKER` | `tcp://[::1]:1883` | `tcp://`, `ssl://`, `mqtts://`, `ws://`, `wss://` |
| `mqtt.username` / `password` / `password_file` | `VHC_MQTT_…` | | |
| `mqtt.client_id` | `VHC_MQTT_CLIENT_ID` | `videohub-control-<node_id>` | |
| `mqtt.base_topic` | `VHC_MQTT_BASE_TOPIC` | `videohub-control` | |
| `mqtt.discovery_prefix` | `VHC_MQTT_DISCOVERY_PREFIX` | `homeassistant` | |
| `mqtt.node_id` | `VHC_MQTT_NODE_ID` | `videohub_control` | `[a-z0-9_-]` |
| `mqtt.keepalive`, `connect_timeout`, `max_reconnect_interval` | | `30s`, `10s`, `1m` | |
| `mqtt.tls.ca_file`, `cert_file`, `key_file`, `server_name`, `insecure_skip_verify` | `VHC_MQTT_TLS_…` | | |

## `defaults` and `videohubs`

Each hub inherits any field it leaves unset from `defaults`.

| key | env suffix | default | description |
|---|---|---|---|
| `name` | `NAME` | (required) | `[a-z0-9_-]`; part of entity IDs and topics |
| `host` | `HOST` | (required) | IPv6/IPv4 address or DNS name (no brackets) |
| `port` | `PORT` | `9990` | Videohub Ethernet Protocol port |
| `timeout` | `TIMEOUT` | `5s` | connecting, receiving the prelude, and waiting for each ACK/NAK |
| `ping_interval` | `PING_INTERVAL` | `30s` | an idle connection is checked with `PING`; no `ACK` within `timeout` reconnects |
| `max_reconnect_interval` | `MAX_RECONNECT_INTERVAL` | `30s` | cap of the exponential reconnect backoff (1s, 2s, 4s, …) |
| `expose` | `EXPOSE` | `listed` | `listed`: only outputs under `outputs`; `all`: every output gets the read-only sensor |
| `lock_aware` | `LOCK_AWARE` | `true` | make the source select unavailable while another client locks the output |
| `source_groups` | (YAML only) | | named input sets: `{cameras: ["1-4"], players: [10, 11]}` |

### `videohubs[].inputs[]`

Optional label overrides. Without an entry, the device's input label is
used; without that, `Input <n>`.

| key | env suffix | description |
|---|---|---|
| `input` | `INPUTS_<i>_INPUT` | 1-based input number |
| `label` | `INPUTS_<i>_LABEL` | the name shown in the select and the sensor |

### `videohubs[].outputs[]`

An output needs an entry only to label it, hide it, or make it routable.

| key | env suffix | description |
|---|---|---|
| `output` | `OUTPUTS_<i>_OUTPUT` | 1-based output number |
| `label` | `OUTPUTS_<i>_LABEL` | friendly name for the HA device (falls back to the device's output label) |
| `sources` | `OUTPUTS_<i>_SOURCES` | the inputs HA may route here; without it the output is read-only |
| `hidden` | `OUTPUTS_<i>_HIDDEN` | no entities at all |

`sources` entries:

| entry | meaning |
|---|---|
| `7` | input 7 |
| `"1-4"` | inputs 1 to 4 |
| `"@cameras"` | every input of the source group `cameras` (groups can't nest) |
| `all` | every input the device has; must be the only entry |

In YAML, `sources` is a list (`[1, "3-5", "@cameras"]`) or a single scalar
(`all`). In the environment it is a comma separated list (`1,3-5,@cameras`).
Inputs beyond the device's input count are ignored with a warning once
connected.

## Option labels

The select's options are the inputs' labels (configured label, else device
label). If two allowed inputs of one output share a label, both get their
number appended: `Camera (#1)`, `Camera (#2)`. When an input is renamed on the
device, the options are updated in HA. Automations that publish to MQTT
directly can also send `#<n>` (1-based input number) instead of the label.
