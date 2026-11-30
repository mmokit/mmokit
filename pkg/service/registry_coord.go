package service

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// CoordRegistry is the coordinator-side roster of running service
// instances across the cluster. Peer to HostRegistry / GatewayRegistry.
//
// Concurrency: protected by mu. All mutations also bump epoch so
// callers can detect changes for PeerList re-broadcast.
type CoordRegistry struct {
	mu        sync.RWMutex
	instances map[string]CoordInstance // by InstanceID
	byKind    map[string][]string      // kind → []instanceID (sorted lex)
	epoch     uint64
}

// CoordInstance is a single live service instance in the cluster.
type CoordInstance struct {
	Kind       string
	InstanceID string
	HostID     string
	JoinedAt   time.Time
}

// NewCoordRegistry returns an empty registry.
func NewCoordRegistry() *CoordRegistry {
	return &CoordRegistry{
		instances: map[string]CoordInstance{},
		byKind:    map[string][]string{},
	}
}

// Register adds an instance. Rejects an InstanceID already in use.
func (r *CoordRegistry) Register(inst CoordInstance) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.instances[inst.InstanceID]; exists {
		return fmt.Errorf("service.CoordRegistry.Register: duplicate instanceID %q", inst.InstanceID)
	}

	r.instances[inst.InstanceID] = inst
	r.byKind[inst.Kind] = append(r.byKind[inst.Kind], inst.InstanceID)
	sort.Strings(r.byKind[inst.Kind])
	r.epoch++
	return nil
}

// Unregister removes an instance.
func (r *CoordRegistry) Unregister(instanceID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	inst, ok := r.instances[instanceID]
	if !ok {
		return
	}
	delete(r.instances, instanceID)

	ids := r.byKind[inst.Kind]
	out := ids[:0]
	for _, id := range ids {
		if id != instanceID {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		delete(r.byKind, inst.Kind)
	} else {
		r.byKind[inst.Kind] = out
	}
	r.epoch++
}

// UnregisterByHost removes every instance owned by hostID. Used when a
// host crashes or gracefully leaves.
func (r *CoordRegistry) UnregisterByHost(hostID string) {
	r.mu.Lock()
	ids := []string{}
	for id, inst := range r.instances {
		if inst.HostID == hostID {
			ids = append(ids, id)
		}
	}
	r.mu.Unlock()
	for _, id := range ids {
		r.Unregister(id)
	}
}

// Snapshot returns the full instance list for PeerList broadcast,
// sorted by (Kind, InstanceID) for stable wire output.
func (r *CoordRegistry) Snapshot() []CoordInstance {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]CoordInstance, 0, len(r.instances))
	for _, inst := range r.instances {
		out = append(out, inst)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out
}

// Epoch returns the current change counter. Callers can compare epochs
// to decide whether a re-broadcast is needed.
func (r *CoordRegistry) Epoch() uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.epoch
}

// InstancesOfKind returns a defensive copy of all live instances for kind.
func (r *CoordRegistry) InstancesOfKind(kind string) []CoordInstance {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := r.byKind[kind]
	out := make([]CoordInstance, 0, len(ids))
	for _, id := range ids {
		out = append(out, r.instances[id])
	}
	return out
}

// Kinds returns the sorted list of kinds currently live.
func (r *CoordRegistry) Kinds() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.byKind))
	for k := range r.byKind {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
