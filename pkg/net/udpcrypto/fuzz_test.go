package udpcrypto

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// fuzzSeed is one committed entry of a fuzz target's seed corpus: a file name
// under testdata/fuzz/<target>/ and the target's arguments, in signature order.
// Unlike pkg/universe and pkg/net/udpproto, whose targets all take a single
// []byte, FuzzSessionOpen takes (uint64, []byte, []byte), so a seed carries
// one value per argument.
//
// The builders return typed seeds rather than these: vet's tests analyzer
// checks each f.Add call's argument types against the target, which it cannot
// do through a spread []any.
type fuzzSeed struct {
	name string
	args []any
}

var updateFuzzCorpus = flag.Bool("update-fuzz-corpus", false,
	"rewrite testdata/fuzz seed corpora from the builders in fuzz_test.go")

// genuinePacket is the one input FuzzSessionOpen expects to authenticate: the
// first packet fuzzPair's client seals. Seal is deterministic for a fixed key,
// salt and counter, so the committed "genuine" seed stays byte-identical
// across runs.
type genuinePacket struct {
	ctr        uint64
	ciphertext []byte
	aad        []byte
}

func newGenuinePacket(tb testing.TB) genuinePacket {
	tb.Helper()
	aad := []byte{0x00, 0x01, 0xde, 0xad, 0xbe, 0xef}
	sender, _ := fuzzPair(tb)
	ctr, ct, err := sender.Seal(nil, []byte("seed payload"), aad)
	if err != nil {
		tb.Fatalf("seed seal: %v", err)
	}
	return genuinePacket{ctr: ctr, ciphertext: ct, aad: aad}
}

// sessionOpenSeed is one FuzzSessionOpen input, in signature order.
type sessionOpenSeed struct {
	name       string
	ctr        uint64
	ciphertext []byte
	aad        []byte
}

// sessionOpenSeeds are the genuine packet and the forgeries one step from it.
func sessionOpenSeeds(good genuinePacket) []sessionOpenSeed {
	ctr, ct, aad := good.ctr, good.ciphertext, good.aad
	return []sessionOpenSeed{
		{"genuine", ctr, ct, aad},
		{"counter-moved", ctr + 1, ct, aad},
		{"header-substituted", ctr, ct, []byte{0x00, 0x02}},
		{"counter-zero", 0, ct, aad},
		{"truncated-tag", ctr, ct[:len(ct)-1], aad},
		{"extended", ctr, append(bytes.Clone(ct), 0x00), aad},
		{"empty", ctr, []byte{}, []byte{}},
		{"tag-sized-zeroes", 1, make([]byte, TagSize), []byte{}},
		{"max-counter", ^uint64(0), make([]byte, TagSize+1), aad},
	}
}

// FuzzSessionOpen feeds attacker-controlled bytes to the receive path.
//
// Open runs on the packet-receive goroutine, on bytes that arrive from an
// unauthenticated UDP socket before anything has vouched for them, so a panic
// here is reachable by anyone who can send a datagram. Every input must be
// rejected cleanly rather than crashing the listener.
//
// No recover(): a panic is a finding, not noise to be swallowed. This matches
// FuzzUDPProtoDecode's stance in pkg/net/udpproto.
//
// The invariant is exact rather than "nothing authenticates": one seed IS a
// genuine packet, because the interesting mutations are the ones a byte away
// from valid. So a packet authenticates if and only if it is byte-identical to
// what Seal produced, under the same counter and the same AAD. Anything else
// authenticating means the tag, the counter binding or the AAD binding is not
// doing its job.
func FuzzSessionOpen(f *testing.F) {
	good := newGenuinePacket(f)
	for _, s := range sessionOpenSeeds(good) {
		f.Add(s.ctr, s.ciphertext, s.aad)
	}
	goodCtr, goodCT, aad := good.ctr, good.ciphertext, good.aad

	f.Fuzz(func(t *testing.T, ctr uint64, ciphertext, aad2 []byte) {
		// A fresh receiver per input: the fuzzer must not be able to make one
		// call's replay-window state decide the next call's outcome.
		_, recv := fuzzPair(t)
		out, err := recv.Open(nil, ctr, ciphertext, aad2)

		genuine := ctr == goodCtr &&
			bytes.Equal(ciphertext, goodCT) &&
			bytes.Equal(aad2, aad)

		if err == nil && !genuine {
			t.Fatalf("forged packet authenticated: ctr=%d len=%d aad=%x out=%q",
				ctr, len(ciphertext), aad2, out)
		}
		if err != nil && out != nil {
			t.Fatalf("Open returned plaintext alongside error %v", err)
		}
	})
}

// replayWindowSeed is one FuzzReplayWindow input: big-endian counters, eight
// bytes each.
type replayWindowSeed struct {
	name     string
	counters []byte
}

func replayWindowSeeds() []replayWindowSeed {
	return []replayWindowSeed{
		{"single-counter", []byte{0, 0, 0, 0, 0, 0, 0, 1}},
		// The maximum counter twice: a jump far wider than the window, then a
		// replay of it.
		{"max-counter-twice", bytes.Repeat([]byte{0xff}, 16)},
		// Eight zero counters, every one of which the loop skips as invalid.
		{"zero-counters", make([]byte, 64)},
	}
}

// FuzzReplayWindow drives the sliding window with arbitrary counter sequences.
// It must never panic — the shift arithmetic in commit is the risk, since a
// jump larger than the window width would be an out-of-range shift if the
// bounds check were dropped — and a committed counter must never afterwards
// report as unseen, which is the property replay rejection rests on.
func FuzzReplayWindow(f *testing.F) {
	for _, s := range replayWindowSeeds() {
		f.Add(s.counters)
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		var w replayWindow
		// Consume the input eight bytes at a time as counters, so the fuzzer
		// reaches the large-jump paths rather than only small increments.
		for i := 0; i+8 <= len(raw); i += 8 {
			ctr := binary.BigEndian.Uint64(raw[i : i+8])
			if ctr == 0 {
				continue
			}
			if w.check(ctr) {
				w.commit(ctr)
				if w.check(ctr) {
					t.Fatalf("counter %d still reported unseen after commit", ctr)
				}
			}
		}
	})
}

func fuzzPair(tb testing.TB) (client, server *Session) {
	tb.Helper()
	k := testKey(0x5a)
	salt := []byte("fuzz-salt")
	c, err := NewSession(k, RoleClient, salt)
	if err != nil {
		tb.Fatalf("client session: %v", err)
	}
	s, err := NewSession(k, RoleServer, salt)
	if err != nil {
		tb.Fatalf("server session: %v", err)
	}
	return c, s
}

// marshalFuzzCorpusFile renders one seed in Go's testdata/fuzz encoding: a
// version line, then one line per argument in the form Go's own corpus writer
// uses, so a seed and a crasher the fuzzer writes look alike. Only the
// argument types this package's targets take are supported.
func marshalFuzzCorpusFile(tb testing.TB, args []any) []byte {
	tb.Helper()
	out := []byte("go test fuzz v1\n")
	for _, arg := range args {
		switch v := arg.(type) {
		case uint64:
			out = fmt.Appendf(out, "uint64(%d)\n", v)
		case []byte:
			out = fmt.Appendf(out, "[]byte(%q)\n", v)
		default:
			tb.Fatalf("marshalFuzzCorpusFile: unsupported fuzz argument type %T", arg)
		}
	}
	return out
}

// TestFuzzSeedCorpus keeps the committed seeds and the builders that produced
// them in one piece. See pkg/universe/fuzz_corpus_test.go for why the corpora
// are tracked and why extra files in the directory are tolerated.
func TestFuzzSeedCorpus(t *testing.T) {
	corpora := map[string][]fuzzSeed{}
	for _, s := range sessionOpenSeeds(newGenuinePacket(t)) {
		corpora["FuzzSessionOpen"] = append(corpora["FuzzSessionOpen"],
			fuzzSeed{name: s.name, args: []any{s.ctr, s.ciphertext, s.aad}})
	}
	for _, s := range replayWindowSeeds() {
		corpora["FuzzReplayWindow"] = append(corpora["FuzzReplayWindow"],
			fuzzSeed{name: s.name, args: []any{s.counters}})
	}
	for target, seeds := range corpora {
		if len(seeds) == 0 {
			t.Fatalf("%s: seed builder produced no seeds", target)
		}
		dir := filepath.Join("testdata", "fuzz", target)
		for _, seed := range seeds {
			path := filepath.Join(dir, seed.name)
			want := marshalFuzzCorpusFile(t, seed.args)

			if *updateFuzzCorpus {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", dir, err)
				}
				if err := os.WriteFile(path, want, 0o644); err != nil {
					t.Fatalf("write %s: %v", path, err)
				}
				t.Logf("wrote %s (%d args)", path, len(seed.args))
				continue
			}

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("seed corpus entry missing: %v\nRun `just fuzz-corpus` to regenerate.", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s is stale.\n got %q\nwant %q\nRun `just fuzz-corpus` to regenerate.",
					path, got, want)
			}
		}
	}
}
