package status

import "slices"

// Live is what the web console asks for again and again.
type Live struct {
	Machine Machine  `json:"machine"`
	Build   string   `json:"build,omitempty"`
	Guests  []*Guest `json:"workloads"`
	Total   uint64   `json:"disk_bytes"` // of the main disk
	Free    uint64   `json:"disk_free_bytes"`
}

func (s Source) Live() (*Live, error) {
	var m machineState
	if err := s.read(stateMachine, &m); err != nil {
		return nil, err
	}
	// Children of a native program and shells in a container are not listed.
	m.Processes = slices.DeleteFunc(m.Processes, func(p processState) bool { return p.Child })
	out := &Live{Machine: m.host(), Build: m.Build, Guests: s.guests(&m)}
	var v volumesState
	if err := s.read(stateVolumes, &v); err != nil {
		return nil, err
	}
	for _, d := range v.Disks {
		if d.Disk == "" {
			out.Total, out.Free = d.Total, d.Free
		}
	}
	return out, nil
}
