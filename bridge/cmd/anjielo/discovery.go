package main

// Entity descriptions served by GET /api/discovery. The key of each entity is
// a stable identifier (the integration builds unique ids and translation keys
// from it); topics are relative to the API and named after the entity key.

// entity is one Home Assistant entity: its platform (component), its key and
// its description (name, icon, topics, options…).
type entity struct {
	component, key string
	conf           map[string]any
}

// Topics shared by the Handler, the snapshotter and Discovery.
const (
	topicBridge       = "bridge"       // "online" / "offline": the bridge process
	topicAvailability = "availability" // "online" / "offline": the intercom session
	// RFC 3339 time of the last availability change (published before it).
	topicAvailabilitySince = "availability_since"
)

func stateTopic(key string) string { return "state/" + key }
func cmdTopic(key string) string   { return "cmd/" + key }
func eventTopic(key string) string { return "event/" + key }
func imageTopic(kind string) string {
	return "image/" + kind
}

// seriesTopic announces the photos taken after an event's first photo.
func seriesTopic(kind string) string { return "photos/" + kind }

// Photo kinds (image/<kind>, GET /api/image/<kind>).
const (
	photoDoorbell = "doorbell"
	photoMotion   = "motion"
	photoAlert    = "alert"
	// Photos taken when the gate / lock opens: announced and served like the
	// others, but without an image entity (only the integration's activity log
	// uses them). Same names as the unlockEvs kinds.
	photoGate = "gate"
	photoLock = "lock"
)

// photoKinds lists every photo kind (restored from PHOTO_DIR at start).
var photoKinds = []string{photoDoorbell, photoMotion, photoAlert, photoGate, photoLock}

func Discovery() []entity {
	type m = map[string]any
	ent := func(component, key string, conf m) entity { return entity{component, key, conf} }
	event := func(key string, conf m) entity {
		conf["state_topic"] = eventTopic(key)
		conf["json_attributes_topic"] = eventTopic(key)
		return ent("event", key, conf)
	}
	photo := func(key, kind, name string) entity {
		return ent("image", key, m{"name": name, "image_topic": imageTopic(kind),
			"image_encoding": "b64", "content_type": "image/jpeg"})
	}
	return []entity{
		event("doorbell", m{"name": "Doorbell", "device_class": "doorbell", "event_types": []string{"ring"}}),
		event("motion", m{"name": "Motion", "device_class": "motion", "event_types": []string{"detected"}}),
		event("alert", m{"name": "Alert", "icon": "mdi:bell-alert", "event_types": alarmEventTypes}),
		photo("doorbell_photo", photoDoorbell, "Doorbell photo"),
		photo("motion_photo", photoMotion, "Motion photo"),
		photo("alert_photo", photoAlert, "Alert photo"),
		ent("button", "open_lock", m{"name": "Open lock", "icon": "mdi:lock-open-variant",
			"command_topic": cmdTopic("open_lock"), "payload_press": "PRESS"}),
		ent("button", "open_gate", m{"name": "Open gate", "icon": "mdi:gate-open",
			"command_topic": cmdTopic("open_gate"), "payload_press": "PRESS"}),
		event("lock_opened", m{"name": "Lock opened", "icon": "mdi:lock-open-variant",
			"event_types": []string{"opened"}}),
		event("gate_opened", m{"name": "Gate opened", "icon": "mdi:gate-open",
			"event_types": []string{"opened"}}),
		ent("switch", "motion_detection", m{"name": "Motion detection", "entity_category": "config",
			"state_topic": stateTopic("motion_detection"), "command_topic": cmdTopic("motion_detection"),
			"payload_on": "true", "payload_off": "false"}),
		ent("switch", "motion_zone", m{"name": "Motion zone", "entity_category": "config",
			"state_topic": stateTopic("motion_zone"), "command_topic": cmdTopic("motion_zone"),
			"payload_on": "true", "payload_off": "false"}),
		ent("select", "motion_sensitivity", m{"name": "Motion sensitivity", "entity_category": "config",
			"options":     values(sensitivity),
			"state_topic": stateTopic("motion_sensitivity"), "command_topic": cmdTopic("motion_sensitivity")}),
		ent("sensor", "sd_card", m{"name": "SD card", "entity_category": "diagnostic",
			"device_class": "enum", "options": values(sdStatus),
			"state_topic": stateTopic("sd_card")}),
		ent("sensor", "doors", m{"name": "Doors", "entity_category": "diagnostic", "icon": "mdi:door",
			"state_topic": stateTopic("doors"), "json_attributes_topic": stateTopic("doors_attr")}),
		ent("select", "alarm_interval", m{"name": "Alarm interval", "entity_category": "config",
			"icon": "mdi:timer-cog-outline", "options": values(alarmInterval),
			"state_topic": stateTopic("alarm_interval"), "command_topic": cmdTopic("alarm_interval")}),
		ent("sensor", "detection_zone", m{"name": "Detection zone", "entity_category": "diagnostic",
			"icon": "mdi:vector-polygon", "state_topic": stateTopic("detection_zone"),
			"json_attributes_topic": stateTopic("detection_zone_attr")}),
	}
}
