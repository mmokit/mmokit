package admin

import (
	"encoding/json"
	"testing"

	"github.com/mmokit/mmokit/pkg/admintopic"
	"github.com/mmokit/mmokit/pkg/universe"
)

// TestRemoteAdminTopicBridge_PublishesRawJSON proves the coordinator-side
// bridge re-publishes a forwarded payload verbatim as json.RawMessage, so SSE
// subscribers observe the identical shape a local publish would produce.
func TestRemoteAdminTopicBridge_PublishesRawJSON(t *testing.T) {
	t.Parallel()
	proc := &universe.Process{}
	t.Cleanup(func() { admintopic.ForgetBus(proc) })

	bus := admintopic.BusFor(proc)
	sub := &captureSub{}
	bus.Subscribe(sub, "tunables")
	t.Cleanup(func() { bus.Unsubscribe(sub) })

	fn := remoteAdminTopicBridge(proc)
	want := `{"system":"wave","rows":[]}`
	fn("tunables", []byte(want))
	bus.Drain()

	sub.mu.Lock()
	defer sub.mu.Unlock()
	got := sub.events["tunables"]
	if len(got) != 1 {
		t.Fatalf("got %d deliveries on tunables, want 1", len(got))
	}
	raw, ok := got[0].(json.RawMessage)
	if !ok {
		t.Fatalf("payload type = %T, want json.RawMessage", got[0])
	}
	if string(raw) != want {
		t.Errorf("payload = %s, want %s", raw, want)
	}
}

// TestRegisterInstallsServerFactory: Register is what links the dashboard into
// a process; without it Config.Admin.ServerFactory stays nil and Build turns
// the dashboard off (pkg/universe TestBuild_AdminNotLinkedDegrades).
func TestRegisterInstallsServerFactory(t *testing.T) {
	p := universe.New(universe.Config{Mode: "all"})
	if p.Config().Admin.ServerFactory != nil {
		t.Fatal("ServerFactory set before Register: the core must not install the dashboard")
	}
	Register(p)
	if p.Config().Admin.ServerFactory == nil {
		t.Fatal("Register did not install Config.Admin.ServerFactory")
	}
}
