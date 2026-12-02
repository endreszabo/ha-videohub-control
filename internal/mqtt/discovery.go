package mqtt

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/endreszabo/ha-videohub-control/internal/control"
	"github.com/endreszabo/ha-videohub-control/internal/store"
)

// Message is a retained MQTT message.
type Message struct {
	Topic   string
	Payload []byte
}

// Topics computes all topic names.
type Topics struct {
	Base, Node, Prefix string
}

func (t Topics) root() string                      { return t.Base + "/" + t.Node }
func (t Topics) Availability() string              { return t.root() + "/availability" }
func (t Topics) HubAvailability(hub string) string { return t.root() + "/" + hub + "/availability" }
func (t Topics) HubState(hub string) string        { return t.root() + "/" + hub + "/state" }
func (t Topics) OutputState(hub, key string) string {
	return t.root() + "/" + hub + "/" + key + "/state"
}
func (t Topics) Command(hub, key, action string) string {
	return t.root() + "/" + hub + "/" + key + "/" + action + "/set"
}
func (t Topics) CommandWildcard() string { return t.root() + "/+/+/+/set" }

// ParseCommand splits a command topic into hub, output key and action.
func (t Topics) ParseCommand(topic string) (hub, key, action string, ok bool) {
	rest, found := strings.CutPrefix(topic, t.root()+"/")
	if !found {
		return "", "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[3] != "set" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func (t Topics) config(component, objectID string) string {
	return t.Prefix + "/" + component + "/" + t.Node + "/" + objectID + "/config"
}

// DiscoveryWildcard matches every discovery topic owned by this node.
func (t Topics) DiscoveryWildcard() string { return t.Prefix + "/+/" + t.Node + "/+/config" }

// HAStatus is where Home Assistant announces restarts (birth message).
func (t Topics) HAStatus() string { return t.Prefix + "/status" }

type haDevice struct {
	Identifiers  []string `json:"identifiers"`
	Name         string   `json:"name"`
	Manufacturer string   `json:"manufacturer,omitempty"`
	Model        string   `json:"model,omitempty"`
	SWVersion    string   `json:"sw_version,omitempty"`
	SerialNumber string   `json:"serial_number,omitempty"`
	ViaDevice    string   `json:"via_device,omitempty"`
}

type haOrigin struct {
	Name       string `json:"name"`
	SWVersion  string `json:"sw_version,omitempty"`
	SupportURL string `json:"support_url,omitempty"`
}

type availability struct {
	Topic         string `json:"topic"`
	ValueTemplate string `json:"value_template,omitempty"`
}

type entity struct {
	Name                string         `json:"name"`
	UniqueID            string         `json:"unique_id"`
	DeviceClass         string         `json:"device_class,omitempty"`
	EntityCategory      string         `json:"entity_category,omitempty"`
	Icon                string         `json:"icon,omitempty"`
	StateTopic          string         `json:"state_topic,omitempty"`
	ValueTemplate       string         `json:"value_template,omitempty"`
	JSONAttributesTopic string         `json:"json_attributes_topic,omitempty"`
	CommandTopic        string         `json:"command_topic,omitempty"`
	PayloadOn           string         `json:"payload_on,omitempty"`
	PayloadOff          string         `json:"payload_off,omitempty"`
	Options             []string       `json:"options,omitempty"`
	Availability        []availability `json:"availability,omitempty"`
	AvailabilityMode    string         `json:"availability_mode,omitempty"`
	Device              *haDevice      `json:"device"`
	Origin              *haOrigin      `json:"origin"`
}

const projectURL = "https://github.com/endreszabo/ha-videohub-control"

type builder struct {
	t       Topics
	version string
	out     []Message
}

func (b *builder) add(component, objectID string, e entity) {
	e.Origin = &haOrigin{Name: "videohub-control", SWVersion: b.version, SupportURL: projectURL}
	payload, _ := json.Marshal(e)
	b.out = append(b.out, Message{Topic: b.t.config(component, objectID), Payload: payload})
}

func hubDeviceID(t Topics, hub string) string { return t.Node + "_" + hub }

// HubDiscovery returns the discovery messages for a hub's own entities.
func HubDiscovery(t Topics, h store.Hub, version string) []Message {
	b := &builder{t: t, version: version}
	model := h.Model
	if model == "" {
		model = "Videohub"
	}
	dev := &haDevice{
		Identifiers:  []string{hubDeviceID(t, h.Name)},
		Name:         h.Name,
		Manufacturer: "Blackmagic Design",
		Model:        model,
		SerialNumber: h.UniqueID,
	}
	if h.ProtocolVersion != "" {
		dev.SWVersion = "protocol " + h.ProtocolVersion
	}
	b.add("binary_sensor", h.Name+"_connected", entity{
		Name: "Connected", UniqueID: hubDeviceID(t, h.Name) + "_connected", DeviceClass: "connectivity", EntityCategory: "diagnostic",
		StateTopic: t.HubAvailability(h.Name), PayloadOn: "online", PayloadOff: "offline",
		JSONAttributesTopic: t.HubState(h.Name), Availability: []availability{{Topic: t.Availability()}}, Device: dev,
	})
	return b.out
}

// OutputDiscovery returns the discovery messages for one output: always a
// read-only "Current source" sensor, plus a "Source" select listing only the
// allowed inputs when the output may be routed.
func OutputDiscovery(t Topics, o store.Output, version string) []Message {
	b := &builder{t: t, version: version}
	key := o.Key()
	name := o.Hub + " Output " + strconv.Itoa(o.Number)
	if o.Label != "" && o.Label != "Output "+strconv.Itoa(o.Number) {
		name += " (" + o.Label + ")"
	}
	id := t.Node + "_" + o.Hub + "_" + key
	dev := &haDevice{
		Identifiers:  []string{id},
		Name:         name,
		Manufacturer: "Blackmagic Design",
		Model:        "Videohub output",
		ViaDevice:    hubDeviceID(t, o.Hub),
	}
	obj := o.Hub + "_" + key
	state := t.OutputState(o.Hub, key)
	avail := []availability{{Topic: t.Availability()}, {Topic: t.HubAvailability(o.Hub)}}

	b.add("sensor", obj+"_current_source", entity{
		Name: "Current source", UniqueID: id + "_current_source", Icon: "mdi:video-input-hdmi",
		StateTopic: state, ValueTemplate: "{{ value_json.input_label }}",
		JSONAttributesTopic: state, Availability: avail, AvailabilityMode: "all", Device: dev,
	})
	if o.CanRoute {
		selAvail := avail
		if o.LockAware {
			selAvail = append(selAvail[:len(avail):len(avail)], availability{
				Topic: state, ValueTemplate: "{{ 'offline' if value_json.lock == 'locked' else 'online' }}",
			})
		}
		// An input outside the allowed list has no option: report None so
		// the select shows unknown instead of rejecting the state.
		b.add("select", obj+"_source", entity{
			Name: "Source", UniqueID: id + "_source", Icon: "mdi:video-switch",
			StateTopic: state, ValueTemplate: "{{ value_json.option if value_json.option else 'None' }}",
			CommandTopic: t.Command(o.Hub, key, control.ActionSource),
			Options:      o.Options(), Availability: selAvail, AvailabilityMode: "all", Device: dev,
		})
	}
	return b.out
}
