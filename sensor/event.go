package main

import (
	"encoding/json"
	"time"
)

// kernelEvent is the part of Tetragon's JSON export that the sensor uses.
type kernelEvent struct {
	Time   time.Time `json:"time"`
	Kprobe *struct {
		Function string  `json:"function_name"`
		Process  process `json:"process"`
		Args     []struct {
			Socket *socket `json:"sock_arg"`
			Int    *int64  `json:"int_arg"`
		} `json:"args"`
	} `json:"process_kprobe"`
}

type process struct {
	Binary string `json:"binary"`
	Pod    *struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		UID       string `json:"uid"`
		Container struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			PID  int    `json:"pid"`
		} `json:"container"`
	} `json:"pod"`
}

type socket struct {
	LocalAddress  string `json:"saddr"`
	LocalPort     int    `json:"sport"`
	RemoteAddress string `json:"daddr"`
	RemotePort    int    `json:"dport"`
	State         string `json:"state"`
	Cookie        string `json:"cookie"`
}

func parseEvent(line []byte) (kernelEvent, error) {
	var event kernelEvent
	err := json.Unmarshal(line, &event)
	return event, err
}

// connected is false for a socket that never completed the handshake. A refused connection goes
// straight from TCP_SYN_SENT to TCP_CLOSE.
func (s socket) connected() bool {
	return s.State != "TCP_SYN_SENT" && s.State != "TCP_CLOSE"
}
