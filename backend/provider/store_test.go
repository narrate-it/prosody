package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testManifest() Manifest {
	return Manifest{
		Model:            "fixture/model",
		GenerationID:     "gen-1",
		RequestID:        "req-1",
		PromptTokens:     11,
		CompletionTokens: 7,
		CostMicroUSD:     7,
		CostBasis:        string(BasisActual),
		CreatedAtUTC:     time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestStorePutGetRoundTrip(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []Kind{KindScript, KindAudio} {
		data := []byte("artifact bytes for " + kind)
		digest, err := s.Put(context.Background(), kind, data, testManifest())
		if err != nil {
			t.Fatalf("%s put: %v", kind, err)
		}
		if digest != digestOf(data) {
			t.Fatalf("%s digest mismatch", kind)
		}
		got, m, err := s.Get(context.Background(), kind, digest)
		if err != nil {
			t.Fatalf("%s get: %v", kind, err)
		}
		if !bytes.Equal(got, data) || m.SHA256 != digest || m.SizeBytes != int64(len(data)) || m.Kind != kind {
			t.Fatalf("%s round trip mismatch: %+v", kind, m)
		}
		if m.GenerationID != "gen-1" || m.CostMicroUSD != 7 || m.CostBasis != string(BasisActual) {
			t.Fatalf("%s manifest observation lost: %+v", kind, m)
		}
	}
}

func TestStoreRefusesInvalidArtifacts(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	if _, err := s.Put(context.Background(), KindScript, nil, testManifest()); err == nil {
		t.Fatal("expected empty refusal")
	}
	if _, err := s.Put(context.Background(), Kind("video"), []byte("x"), testManifest()); err == nil {
		t.Fatal("expected unknown kind refusal")
	}
	if _, err := s.Put(context.Background(), KindScript, bytes.Repeat([]byte("x"), maxScriptArtifactBytes+1), testManifest()); err == nil {
		t.Fatal("expected oversize script refusal")
	}
	bad := testManifest()
	bad.CostMicroUSD = -1
	if _, err := s.Put(context.Background(), KindScript, []byte("x"), bad); err == nil {
		t.Fatal("expected negative cost refusal")
	}
	bad = testManifest()
	bad.CreatedAtUTC = "not-a-time"
	if _, err := s.Put(context.Background(), KindScript, []byte("x"), bad); err == nil {
		t.Fatal("expected invalid timestamp refusal")
	}
	bad = testManifest()
	bad.Model = ""
	if _, err := s.Put(context.Background(), KindScript, []byte("x"), bad); err == nil {
		t.Fatal("expected missing model refusal")
	}
}

func TestStorePutIsIdempotentAndPreservesFirstObservation(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	data := []byte("same bytes")
	first := testManifest()
	d1, err := s.Put(context.Background(), KindScript, data, first)
	if err != nil {
		t.Fatal(err)
	}
	second := testManifest()
	second.GenerationID = "gen-2"
	d2, err := s.Put(context.Background(), KindScript, data, second)
	if err != nil || d1 != d2 {
		t.Fatalf("repeat put failed: %v", err)
	}
	_, m, err := s.Get(context.Background(), KindScript, d1)
	if err != nil {
		t.Fatal(err)
	}
	if m.GenerationID != "gen-1" {
		t.Fatalf("first observation overwritten: %+v", m)
	}
}

func TestStoreHealsOrphanedPayloadFromCrashWindow(t *testing.T) {
	root := t.TempDir()
	s, _ := OpenStore(root)
	data := []byte("payload written before crash")
	digest := digestOf(data)
	dir := filepath.Join(root, string(KindScript), digest[:2])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, digest+".bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// Manifest absent: the crash window between payload and manifest.
	if _, _, err := s.Get(context.Background(), KindScript, digest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing-manifest refusal, got %v", err)
	}
	if _, err := s.Put(context.Background(), KindScript, data, testManifest()); err != nil {
		t.Fatalf("healing put failed: %v", err)
	}
	if _, _, err := s.Get(context.Background(), KindScript, digest); err != nil {
		t.Fatalf("healed artifact unreadable: %v", err)
	}
}

func TestStoreRefusesCorruptedPayload(t *testing.T) {
	root := t.TempDir()
	s, _ := OpenStore(root)
	data := []byte("original")
	digest, err := s.Put(context.Background(), KindScript, data, testManifest())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, string(KindScript), digest[:2], digest+".bin")
	if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(context.Background(), KindScript, digest); err == nil {
		t.Fatal("corrupted payload served")
	}
	// A repeat Put must also refuse rather than bless the corruption.
	if _, err := s.Put(context.Background(), KindScript, data, testManifest()); err == nil {
		t.Fatal("put overwrote corrupted payload without verification")
	}
}

func TestStoreRefusesCorruptedOrMismatchedManifest(t *testing.T) {
	root := t.TempDir()
	s, _ := OpenStore(root)
	data := []byte("payload")
	digest, _ := s.Put(context.Background(), KindScript, data, testManifest())
	mPath := filepath.Join(root, string(KindScript), digest[:2], digest+".json")

	if err := os.WriteFile(mPath, []byte(`{"kind":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(context.Background(), KindScript, digest); err == nil {
		t.Fatal("malformed manifest served")
	}

	m := testManifest()
	m.Kind, m.SHA256, m.SizeBytes = KindScript, digest, int64(len(data))+1
	mb, _ := json.Marshal(m)
	if err := os.WriteFile(mPath, mb, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(context.Background(), KindScript, digest); err == nil {
		t.Fatal("size-mismatched manifest served")
	}
}

func TestStoreRefusesInvalidReferences(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	for _, digest := range []string{"", "../../etc/passwd", strings.Repeat("g", 64), strings.Repeat("A", 64), "abcd"} {
		if _, _, err := s.Get(context.Background(), KindScript, digest); err == nil {
			t.Fatalf("expected refusal for digest %q", digest)
		}
	}
	if _, _, err := s.Get(context.Background(), Kind("video"), digestOf([]byte("x"))); err == nil {
		t.Fatal("expected unknown kind refusal")
	}
}

func TestStoreKindIsolation(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	data := []byte("identical bytes")
	digest, err := s.Put(context.Background(), KindScript, data, testManifest())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(context.Background(), KindAudio, digest); err == nil {
		t.Fatal("script served as audio")
	}
	if _, err := s.Put(context.Background(), KindAudio, data, testManifest()); err != nil {
		t.Fatal(err)
	}
	if _, m, err := s.Get(context.Background(), KindAudio, digest); err != nil || m.Kind != KindAudio {
		t.Fatalf("audio copy failed: %v", err)
	}
}

func TestStoreHonorsCancellation(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Put(ctx, KindScript, []byte("x"), testManifest()); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if _, _, err := s.Get(ctx, KindScript, digestOf([]byte("x"))); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestStoreLeavesNoTempFiles(t *testing.T) {
	root := t.TempDir()
	s, _ := OpenStore(root)
	if _, err := s.Put(context.Background(), KindScript, []byte("x"), testManifest()); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
