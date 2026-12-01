package universe

import (
	"context"
	"flag"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/internal/mesh"
)

// TestNew_ClusterSecretFallsBackWithoutBindFlags pins the same §6.8.4 trap
// TestNew_WireLimitsFallBackWithoutBindFlags pins, for the cluster secret.
//
// New's `if !flag.Parsed()` guard is always false under `go test`, so BindFlags
// never runs and its MMO_CLUSTER_SECRET read never fires. If the env read lived
// only in BindFlags, every test fixture and every game that calls flag.Parse
// itself would silently come up with no secret.
func TestNew_ClusterSecretFallsBackWithoutBindFlags(t *testing.T) {
	if !flag.Parsed() {
		t.Fatal("flag.Parsed() is false under go test; the premise of this test " +
			"(and of New's guard) has changed")
	}

	t.Setenv(clusterSecretEnvVar, "from-env")

	c := New(Config{Mode: "all"})
	if got := c.cfg.ClusterSecret; got != "from-env" {
		t.Fatalf("ClusterSecret = %q, want %q from the env fallback in New", got, "from-env")
	}
}

// TestNew_ClusterSecretFieldBeatsEnv pins the precedence order's lower half.
// The flag > env half is exercised by BindFlags in a real process; here the
// preset field must win over the environment because a caller that set the
// field in Go was explicit about it.
func TestNew_ClusterSecretFieldBeatsEnv(t *testing.T) {
	t.Setenv(clusterSecretEnvVar, "from-env")

	c := New(Config{Mode: "all", ClusterSecret: "from-field"})
	if got := c.cfg.ClusterSecret; got != "from-field" {
		t.Fatalf("ClusterSecret = %q, want the preset field to beat the env", got)
	}
}

// TestClusterSecretFingerprint_NeverContainsTheSecret is the guard against
// someone "improving" the log line by including the value. A fingerprint that
// leaks its input is worse than no log line at all: remote hosts forward their
// logs over the very channel the secret protects.
func TestClusterSecretFingerprint_NeverContainsTheSecret(t *testing.T) {
	const secret = "super-secret-value"
	fp := clusterSecretFingerprint(secret)

	if strings.Contains(fp, secret) {
		t.Fatalf("fingerprint %q contains the secret", fp)
	}
	if len(fp) != 8 {
		t.Fatalf("fingerprint %q has length %d, want 8 hex chars (4 bytes)", fp, len(fp))
	}
	if fp == clusterSecretFingerprint(secret+"x") {
		t.Fatal("fingerprint does not distinguish different secrets")
	}
	if fp != clusterSecretFingerprint(secret) {
		t.Fatal("fingerprint is not stable across calls")
	}
}

// meshAuthPair stands up two real HostNetworks on ":0" with the given secrets
// and returns them plus B's destination cell inbox.
//
// Deliberately raw NewHostNetwork rather than the "all" preset: the all preset
// assigns Host.Network only under --inproc-transport=mesh, and then an
// in-memory one that carries no secret, so routeInboundFrame never sees a gRPC
// stream's identity there. A criterion-3 test written against "all" is a false
// pass.
func meshAuthPair(t *testing.T, secretA, secretB string) (*HostNetwork, *HostNetwork, chan CellMessage) {
	t.Helper()
	hostA := NewHost("auth-a")
	hostB := NewHost("auth-b")

	netA, err := NewHostNetwork(hostA, ":0", testHostNetworkLogger(t), 50*time.Millisecond, testMeshTLS(t), secretA)
	if err != nil {
		t.Fatalf("NewHostNetwork A: %v", err)
	}
	netB, err := NewHostNetwork(hostB, ":0", testHostNetworkLogger(t), 50*time.Millisecond, testMeshTLS(t), secretB)
	if err != nil {
		t.Fatalf("NewHostNetwork B: %v", err)
	}
	t.Cleanup(func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = netA.Close() }()
		go func() { defer wg.Done(); _ = netB.Close() }()
		wg.Wait()
	})

	cellB := NewCell("cell_0_0", CellID{X: 0, Y: 0})
	cellB.Inbox = make(chan CellMessage, 16)
	hostB.AddCell(CellID{X: 0, Y: 0}, cellB)

	return netA, netB, cellB.Inbox
}

func meshAuthBorderFrame(t *testing.T) *meshpb.MeshFrame {
	t.Helper()
	frame, err := encodeCellMessage(CellMessage{
		Type:        MsgBorderFrame,
		FromCellID:  "cell_1_0",
		BorderFrame: []byte{0x01, 0x02, 0x03},
	}, "cell_0_0")
	if err != nil {
		t.Fatalf("encodeCellMessage: %v", err)
	}
	return frame
}

// TestMeshAuth_MatchingSecretDelivers is the positive control for the two tests
// below: with a shared secret the payload plane behaves exactly as before.
func TestMeshAuth_MatchingSecretDelivers(t *testing.T) {
	const secret = "shared-cluster-secret"
	netA, netB, inbox := meshAuthPair(t, secret, secret)

	if err := netA.Connect("auth-b", netB.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitPeers(t, netA, "auth-b")
	if err := netA.SendReliable("auth-b", meshAuthBorderFrame(t)); err != nil {
		t.Fatalf("SendReliable: %v", err)
	}

	select {
	case msg := <-inbox:
		if msg.Type != MsgBorderFrame {
			t.Fatalf("inbox got %v, want MsgBorderFrame", msg.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("authenticated frame never arrived")
	}
}

// TestMeshAuth_WrongSecretDeliversNothing pins criterion 3 on the payload
// plane: a MeshData stream that cannot authenticate delivers no frame to
// routeInboundFrame. The assertion is on delivery rather than on Connect's
// return value because gRPC surfaces a stream-interceptor rejection on the
// first Send/Recv, not necessarily at stream open.
func TestMeshAuth_WrongSecretDeliversNothing(t *testing.T) {
	netA, netB, inbox := meshAuthPair(t, "attacker-guess", "real-cluster-secret")

	_ = netA.Connect("auth-b", netB.Addr(), mesh.PeerNode)
	_ = netA.SendReliable("auth-b", meshAuthBorderFrame(t))

	select {
	case msg := <-inbox:
		t.Fatalf("an unauthenticated frame reached the cell inbox: %v", msg.Type)
	case <-time.After(750 * time.Millisecond):
	}
}

// TestMeshAuth_NoSecretDeliversNothingToEnforcingPeer covers the outsider case
// the wrong-secret test does not: a peer that presents no credential at all.
func TestMeshAuth_NoSecretDeliversNothingToEnforcingPeer(t *testing.T) {
	netA, netB, inbox := meshAuthPair(t, "", "real-cluster-secret")

	_ = netA.Connect("auth-b", netB.Addr(), mesh.PeerNode)
	_ = netA.SendReliable("auth-b", meshAuthBorderFrame(t))

	select {
	case msg := <-inbox:
		t.Fatalf("an unauthenticated frame reached the cell inbox: %v", msg.Type)
	case <-time.After(750 * time.Millisecond):
	}
}

// TestBuild_AutoGeneratesSecretForSelfContainedRoles pins criterion 6. The
// "all" preset must be closed by default — and this must NOT be gated on a
// loopback check, because --control-listen defaults to ":9100" and
// isLoopbackBind treats an empty host as all-interfaces, so the heuristic
// would never fire for the bind every dev recipe actually uses.
func TestBuild_AutoGeneratesSecretForSelfContainedRoles(t *testing.T) {
	for _, mode := range []string{"all", "coordinator,host", "coordinator,host,gateway"} {
		t.Run(mode, func(t *testing.T) {
			c := New(Config{Mode: mode, ControlListen: "", AdminListen: ""})
			c.Build()

			if c.cfg.ClusterSecret == "" {
				t.Fatalf("mode %q left the mesh unauthenticated; criterion 6 requires an auto-generated secret", mode)
			}
			if len(c.cfg.ClusterSecret) < 32 {
				t.Fatalf("generated secret is only %d chars; want 32 bytes of crypto/rand hex", len(c.cfg.ClusterSecret))
			}
		})
	}
}

// TestBuild_GeneratedSecretsAreUnique guards against a constant or a
// process-global sneaking in. A package-level sync.Once value would make every
// in-process fixture agree and look correct here, while breaking every real
// multi-process deployment — five OS processes would each draw their own.
func TestBuild_GeneratedSecretsAreUnique(t *testing.T) {
	a := New(Config{Mode: "all"})
	a.Build()
	b := New(Config{Mode: "all"})
	b.Build()

	if a.cfg.ClusterSecret == b.cfg.ClusterSecret {
		t.Fatal("two processes generated an identical secret; the value is not per-process crypto/rand")
	}
}

// TestClusterSecretPosture_ByRoleSet is the full 6/7 reconciliation matrix.
//
// It drives resolveClusterSecretPosture directly rather than Build: the
// coordinator-bearing modes would each bind a real MeshControl listener on
// :9100 and collide with one another, and the posture decision is a pure
// function of the role set anyway. TestBuild_AutoGeneratesSecretForSelfContainedRoles
// covers the wiring from Build.
func TestClusterSecretPosture_ByRoleSet(t *testing.T) {
	cases := []struct {
		mode         string
		wantGenerate bool
	}{
		// Self-contained: a whole game in one process, which can never dial
		// out, so generating cannot split anything.
		{"all", true},
		{"coordinator,host", true},
		{"coordinator,host,gateway", true},
		// Cluster members: generating here would give each OS process a
		// different secret and no host could ever join.
		{"coordinator", false},
		{"coordinator,gateway", false},
		{"host", false},
		{"gateway", false},
		{"service", false},
		{"gateway,service", false},
	}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			roles, err := ParseRoles(tc.mode)
			if err != nil {
				t.Fatalf("ParseRoles(%q): %v", tc.mode, err)
			}
			c := &Process{Log: testHostNetworkLogger(t)}
			cfg := Config{Mode: tc.mode}

			c.resolveClusterSecretPosture(&cfg, roles)

			if got := cfg.ClusterSecret != ""; got != tc.wantGenerate {
				t.Fatalf("mode %q generated=%v, want %v", tc.mode, got, tc.wantGenerate)
			}
		})
	}
}

// TestClusterSecretPosture_ConfiguredSecretIsNeverOverwritten pins that an
// operator-supplied secret survives on every role set.
func TestClusterSecretPosture_ConfiguredSecretIsNeverOverwritten(t *testing.T) {
	for _, mode := range []string{"all", "coordinator", "host"} {
		t.Run(mode, func(t *testing.T) {
			roles, err := ParseRoles(mode)
			if err != nil {
				t.Fatalf("ParseRoles(%q): %v", mode, err)
			}
			c := &Process{Log: testHostNetworkLogger(t)}
			cfg := Config{Mode: mode, ClusterSecret: "operator-supplied"}

			c.resolveClusterSecretPosture(&cfg, roles)

			if cfg.ClusterSecret != "operator-supplied" {
				t.Fatalf("mode %q overwrote the configured secret with %q", mode, cfg.ClusterSecret)
			}
		})
	}
}

// TestMeshAuth_UnauthenticatedRegisterHostIsRejected pins criterion 2 on the
// control plane: a host presenting no cluster secret is refused, and — the
// half that actually matters — the coordinator's registry is left untouched,
// so nothing downstream can be fooled into assigning it cells.
func TestMeshAuth_UnauthenticatedRegisterHostIsRejected(t *testing.T) {
	coord := New(Config{
		CellsX: 1, CellsY: 1,
		Mode:                "coordinator",
		ControlListen:       "127.0.0.1:0",
		ClusterSecret:       "coord-cluster-secret",
		Headless:            true,
		SettleWindow:        50 * time.Millisecond,
		ShutdownGracePeriod: 50 * time.Millisecond,
	})
	coord.Build()
	t.Cleanup(coord.Shutdown)

	coordAddr := coord.controlListener.Addr().String()

	// A host with NO secret against a coordinator that requires one.
	node := New(Config{
		CellsX: 1, CellsY: 1,
		Mode:                "host",
		CoordinatorAddr:     coordAddr,
		HostID:              "intruder",
		Headless:            true,
		ShutdownGracePeriod: 50 * time.Millisecond,
	})
	node.Build()
	t.Cleanup(node.Shutdown)

	// The client retries with backoff, so poll rather than sleeping once:
	// the assertion is that it never lands, not that it has not landed yet.
	// An absence check across the client's real-time retries, so it watches
	// for a window (the real-time remainder in cluster_fixture_test.go).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h := coord.hostRegistry.Get("intruder"); h != nil {
			t.Fatalf("an unauthenticated host registered: state=%v addr=%q", h.State, h.GrpcAddr)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestMeshAuth_AuthenticatedRegisterHostSucceeds is the positive control for
// the test above: the same topology with a matching secret must register, or
// the negative result proves nothing about authentication.
func TestMeshAuth_AuthenticatedRegisterHostSucceeds(t *testing.T) {
	const secret = "coord-cluster-secret"

	coord := New(Config{
		CellsX: 1, CellsY: 1,
		Mode:                "coordinator",
		ControlListen:       "127.0.0.1:0",
		ClusterSecret:       secret,
		Headless:            true,
		SettleWindow:        50 * time.Millisecond,
		ShutdownGracePeriod: 50 * time.Millisecond,
	})
	coord.Build()
	t.Cleanup(coord.Shutdown)

	node := New(Config{
		CellsX: 1, CellsY: 1,
		Mode:                "host",
		CoordinatorAddr:     coord.controlListener.Addr().String(),
		HostID:              "member",
		ClusterSecret:       secret,
		Headless:            true,
		ShutdownGracePeriod: 50 * time.Millisecond,
	})
	node.Build()
	t.Cleanup(node.Shutdown)

	if !eventually(3*time.Second, func() bool { return coord.hostRegistry.Get("member") != nil }) {
		t.Fatal("an authenticated host never registered; the secret path is broken")
	}
}

// TestMeshAuth_ListenersAreNonPlaintext pins criterion 5 by dialing each mesh
// listener with insecure credentials and asserting the RPC cannot complete.
func TestMeshAuth_ListenersAreNonPlaintext(t *testing.T) {
	coord := New(Config{
		CellsX: 1, CellsY: 1,
		Mode:                "coordinator",
		ControlListen:       "127.0.0.1:0",
		Headless:            true,
		SettleWindow:        50 * time.Millisecond,
		ShutdownGracePeriod: 50 * time.Millisecond,
	})
	coord.Build()
	t.Cleanup(coord.Shutdown)

	_, netB, _ := meshAuthPair(t, "", "")

	// Each listener is probed with its OWN service client. Probing MeshControl
	// with a MeshData client would fail as Unimplemented even over a working
	// TLS channel, and the test would pass for the wrong reason.
	cases := []struct {
		name string
		addr string
		open func(*grpc.ClientConn, context.Context) error
	}{
		{
			name: "MeshControl",
			addr: coord.controlListener.Addr().String(),
			open: func(conn *grpc.ClientConn, ctx context.Context) error {
				s, err := meshpb.NewMeshControlClient(conn).Control(ctx)
				if err != nil {
					return err
				}
				_, err = s.Recv()
				return err
			},
		},
		{
			name: "MeshData",
			addr: netB.Addr(),
			open: func(conn *grpc.ClientConn, ctx context.Context) error {
				s, err := meshpb.NewMeshDataClient(conn).Data(ctx)
				if err != nil {
					return err
				}
				_, err = s.Recv()
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := grpc.NewClient(tc.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatalf("grpc.NewClient: %v", err)
			}
			defer conn.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			// Opening the stream may succeed lazily; the handshake failure
			// surfaces on the first Recv.
			err = tc.open(conn, ctx)
			if err == nil {
				t.Fatalf("%s accepted a plaintext client; the listener is not TLS", tc.name)
			}
			if got := status.Code(err); got == codes.Unimplemented {
				t.Fatalf("%s rejected for the wrong reason (%v) — the probe used the wrong service", tc.name, got)
			}
		})
	}
}

// TestNew_InprocTransportSelectsTheMeshNetwork pins --inproc-transport's
// Config half: "mesh" puts the local host's cells on the process's in-memory
// mesh network, "direct" and the default do not, the env fallback reaches a
// fixture that never binds flags (the CI mesh leg depends on it), and any
// other value is refused. The network itself exists either way: the all
// preset's gateway reaches its host over it (MOD-2.5a).
func TestNew_InprocTransportSelectsTheMeshNetwork(t *testing.T) {
	t.Setenv(inprocTransportEnvVar, "")
	if c := New(Config{Mode: "all"}); c.cfg.InprocTransport != inprocDirect || c.cellsOverMesh || c.memNet == nil {
		t.Fatalf("default: InprocTransport=%q cellsOverMesh=%v network=%v, want direct, false and a network", c.cfg.InprocTransport, c.cellsOverMesh, c.memNet)
	}
	if c := New(Config{Mode: "all", InprocTransport: inprocMesh}); !c.cellsOverMesh {
		t.Fatal(`InprocTransport "mesh" did not put the cells on the in-memory mesh network`)
	}

	t.Setenv(inprocTransportEnvVar, inprocMesh)
	if c := New(Config{Mode: "all"}); c.cfg.InprocTransport != inprocMesh || !c.cellsOverMesh {
		t.Fatalf("env fallback: InprocTransport=%q cellsOverMesh=%v, want mesh and true", c.cfg.InprocTransport, c.cellsOverMesh)
	}
	if c := New(Config{Mode: "all", InprocTransport: inprocDirect}); c.cellsOverMesh {
		t.Fatal("the preset field did not beat the env")
	}

	defer func() {
		if recover() == nil {
			t.Fatal(`New accepted InprocTransport "grpc"`)
		}
	}()
	New(Config{Mode: "all", InprocTransport: "grpc"})
}
