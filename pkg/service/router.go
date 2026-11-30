package service

import (
	"sort"
	"sync"
)

// InstanceRoute is the routing entry for a single live service instance.
type InstanceRoute struct {
	InstanceID string
	HostID     string
}

// ServiceRecord is the package-local mirror of meshpb.ServiceRecord.
// Universe code converts proto messages to []ServiceRecord at the
// PeerList apply boundary so pkg/service avoids importing meshpb.
type ServiceRecord struct {
	Kind       string
	InstanceID string
	HostID     string
}

// RoutingIndex is a non-coordinator process's view of which instances of
// each service kind are live, built from PeerList. Process.HostForServiceKind
// reads it to route service-scoped console commands.
//
// Concurrency: read-heavy. Updated atomically on PeerList apply by
// rebuilding the entire index, which is then swapped under the mu.
type RoutingIndex struct {
	mu        sync.RWMutex
	instances map[string][]InstanceRoute // sorted lex by InstanceID
}

// NewRoutingIndex returns an empty index.
func NewRoutingIndex() *RoutingIndex {
	return &RoutingIndex{instances: map[string][]InstanceRoute{}}
}

// Apply rebuilds the index from a slice of ServiceRecords.
func (r *RoutingIndex) Apply(records []ServiceRecord) {
	inst := map[string][]InstanceRoute{}
	for _, rec := range records {
		inst[rec.Kind] = append(inst[rec.Kind], InstanceRoute{
			InstanceID: rec.InstanceID,
			HostID:     rec.HostID,
		})
	}
	for k := range inst {
		sort.Slice(inst[k], func(i, j int) bool {
			return inst[k][i].InstanceID < inst[k][j].InstanceID
		})
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.instances = inst
}

// InstancesOfKind returns a defensive copy of the live instances for kind,
// sorted by InstanceID.
func (r *RoutingIndex) InstancesOfKind(kind string) []InstanceRoute {
	r.mu.RLock()
	defer r.mu.RUnlock()
	src := r.instances[kind]
	out := make([]InstanceRoute, len(src))
	copy(out, src)
	return out
}
