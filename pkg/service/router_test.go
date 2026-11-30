package service

import "testing"

func TestRoutingIndex_ApplyGroupsAndSortsInstances(t *testing.T) {
	r := NewRoutingIndex()
	r.Apply([]ServiceRecord{
		{Kind: "echo", InstanceID: "host-b-echo-0", HostID: "host-b"},
		{Kind: "echo", InstanceID: "host-a-echo-0", HostID: "host-a"},
		{Kind: "chat", InstanceID: "host-c-chat-0", HostID: "host-c"},
	})
	got := r.InstancesOfKind("echo")
	if len(got) != 2 || got[0].HostID != "host-a" || got[1].HostID != "host-b" {
		t.Fatalf("echo instances = %+v, want host-a then host-b", got)
	}
	if got := r.InstancesOfKind("missing"); len(got) != 0 {
		t.Fatalf("missing kind = %+v, want none", got)
	}

	// The returned slice is a copy.
	got[0].HostID = "tampered"
	if r.InstancesOfKind("echo")[0].HostID != "host-a" {
		t.Fatal("InstancesOfKind returned the index's own slice")
	}

	// A later apply replaces the whole index.
	r.Apply([]ServiceRecord{{Kind: "chat", InstanceID: "x", HostID: "h"}})
	if got := r.InstancesOfKind("echo"); len(got) != 0 {
		t.Fatalf("echo survived a PeerList that no longer lists it: %+v", got)
	}
}
