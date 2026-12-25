package main

import (
	"strconv"
	"time"
)

const (
	serviceName  = "box-sensor"
	networkScope = "box-sensor.network"
	healthScope  = "box-sensor.health"
)

type (
	object    = map[string]any
	attribute struct {
		Key   string `json:"key"`
		Value object `json:"value"`
	}
)

func textValue(key, value string) attribute { return attribute{key, object{"stringValue": value}} }
func boolValue(key string, value bool) attribute {
	return attribute{key, object{"boolValue": value}}
}

// OTLP's JSON encoding writes 64-bit integers as strings.
func intValue(key string, value int64) attribute {
	return attribute{key, object{"intValue": strconv.FormatInt(value, 10)}}
}

func textsValue(key string, values []string) attribute {
	list := make([]object, len(values))
	for i, value := range values {
		list[i] = object{"stringValue": value}
	}
	return attribute{key, object{"arrayValue": object{"values": list}}}
}

func nanos(at time.Time) string { return strconv.FormatInt(at.UnixNano(), 10) }

func logsRequest(node string, records []Record) object {
	var connections, reports []object
	for _, record := range records {
		if record.Connection != nil {
			connections = append(connections, connectionLog(*record.Connection))
		}
		if record.Health != nil {
			reports = append(reports, healthLog(*record.Health))
		}
	}
	var scopes []object
	if connections != nil {
		scopes = append(scopes, object{"scope": object{"name": networkScope}, "logRecords": connections})
	}
	if reports != nil {
		scopes = append(scopes, object{"scope": object{"name": healthScope}, "logRecords": reports})
	}
	resource := []attribute{textValue("service.name", serviceName), textValue("k8s.node.name", node)}
	return object{"resourceLogs": []object{{"resource": object{"attributes": resource}, "scopeLogs": scopes}}}
}

func connectionLog(c Connection) object {
	attributes := []attribute{
		textValue("box_sensor.connection.id", c.ID),
		textValue("box_sensor.connection.role", string(c.Role)),
		textValue("box_sensor.connection.state", string(c.State)),
		boolValue("box_sensor.connection.connected", c.Connected),
		intValue("box_sensor.connection.bytes_sent", c.BytesSent),
		intValue("box_sensor.connection.started_at", c.StartedAt.UnixNano()),
		textValue("process.executable.path", c.Binary),
		textValue("network.transport", "tcp"),
		textValue("network.local.address", c.LocalAddress),
		intValue("network.local.port", int64(c.LocalPort)),
		textValue("network.peer.address", c.RemoteAddress),
		intValue("network.peer.port", int64(c.RemotePort)),
	}
	at := c.StartedAt
	if c.EndedAt != nil {
		at = *c.EndedAt
		attributes = append(attributes, intValue("box_sensor.connection.ended_at", at.UnixNano()))
	}
	if c.Pod != nil {
		attributes = append(attributes,
			intValue("box_sensor.process.container_pid", int64(c.ContainerPID)),
			textValue("k8s.namespace.name", c.Pod.Namespace),
			textValue("k8s.pod.name", c.Pod.Name),
			textValue("k8s.pod.uid", c.Pod.UID),
			textValue("k8s.container.name", c.Pod.Container),
			textValue("container.id", c.Pod.ContainerID),
		)
	}
	return object{"timeUnixNano": nanos(at), "eventName": "box_sensor.connection", "attributes": attributes}
}

func healthLog(h Health) object {
	return object{"timeUnixNano": nanos(h.At), "eventName": "box_sensor.health", "attributes": []attribute{
		boolValue("box_sensor.health.healthy", h.Healthy),
		textsValue("box_sensor.health.problems", h.Problems),
		intValue("box_sensor.health.events_read", h.EventsRead),
		intValue("box_sensor.health.events_unreadable", h.EventsUnreadable),
		intValue("box_sensor.health.events_lost", h.EventsLost),
		intValue("box_sensor.health.connections_open", int64(h.ConnectionsOpen)),
		intValue("box_sensor.health.connections_unseen", h.ConnectionsUnseen),
		intValue("box_sensor.health.records_dropped", h.RecordsDropped),
	}}
}
