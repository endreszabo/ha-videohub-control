# Home Assistant

You need the MQTT integration with discovery enabled; no custom integration
is required.

## Devices and entities

**Hub device** (`studio`, manufacturer Blackmagic Design, model and unique ID
as reported by the device):

| entity | description |
|---|---|
| `binary_sensor.studio_connected` | protocol connection is up (diagnostic); attributes: model, friendly name, input/output counts, last error |

**One device per exposed output**, named `<hub> Output <n> (<label>)`, for
example *studio Output 1 (Living room TV)*, and linked to the hub device.
Assign it to the Area where the output ends up.

| entity | when | state |
|---|---|---|
| `sensor.…_current_source` | always | label of the input feeding the output. Attributes: `input` (1-based), `input_label`, `allowed`, `option`, `lock` (`unlocked` / `owned` / `locked`), `output_label`. |
| `select.…_source` | `sources:` configured | one of the allowed inputs; selecting routes the output |

Why both? A `select` can only show one of its options. When the output is
routed to an input outside the allowed list (from the front panel or another
client), the select shows *unknown*, and the sensor still names the real
input. Use the sensor for display and history, and the select for control.

The select is *unavailable* while another client has locked the output
(unless `lock_aware: false`). All output entities become *unavailable* while
the hub is disconnected or the service is offline. Entities of outputs that
are removed, hidden, or no longer routable are deleted from HA at the next
start, once every hub has been connected. Unreachable hubs never lose their
entities.

## Dashboard

A tile per output, with the source picker inline:

```yaml
type: grid
columns: 2
cards:
  - type: tile
    entity: select.studio_output_1_living_room_tv_source
    name: Living room TV
    features:
      - type: select-options
  - type: tile
    entity: sensor.studio_output_5_recorder_current_source
    name: Recorder
```

## Automations and scenes

Scenes work as-is: a scene that includes the select restores the route.

```yaml
scene:
  - name: Movie night
    entities:
      select.studio_output_1_living_room_tv_source: Apple TV
```

Follow a button press:

```yaml
automation:
  - alias: Living room TV shows the door camera when someone rings
    triggers:
      - trigger: state
        entity_id: binary_sensor.doorbell_ring
        to: "on"
    actions:
      - action: select.select_option
        target: {entity_id: select.studio_output_1_living_room_tv_source}
        data: {option: Door camera}
```

Notify when an output was routed to something it shouldn't show:

```yaml
automation:
  - alias: Recorder fed by an unexpected source
    triggers:
      - trigger: state
        entity_id: sensor.studio_output_5_recorder_current_source
    conditions:
      - condition: template
        value_template: "{{ not state_attr(trigger.entity_id, 'allowed') }}"
    actions:
      - action: notify.notify
        data:
          message: "Recorder is now on {{ trigger.to_state.state }}"
```

Note that `allowed` is only meaningful for routable outputs. For read-only
outputs it is always `false`.

## Topics

| topic | payload |
|---|---|
| `videohub-control/<node>/availability` | `online` / `offline` (LWT) |
| `videohub-control/<node>/<hub>/availability` | `online` / `offline` (connection) |
| `videohub-control/<node>/<hub>/state` | hub summary JSON |
| `videohub-control/<node>/<hub>/output_<n>/state` | output JSON (retained) |
| `videohub-control/<node>/<hub>/output_<n>/source/set` | an option label, or `#<n>` for a 1-based input |

Output state example:

```json
{"hub":"studio","output":1,"output_label":"Living room TV","input":10,"input_label":"Apple TV",
 "option":"Apple TV","allowed":true,"lock":"unlocked"}
```

Commands are refused (and logged) unless the output has `sources:` and the
input is among them. Retained commands are ignored.
