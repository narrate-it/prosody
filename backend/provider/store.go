package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind separates artifact classes so a script digest can never be served as
// audio or vice versa.
type Kind string

const (
	KindScript Kind = "script"
	KindAudio  Kind = "audio"

	maxScriptArtifactBytes = 1 << 20
	maxAudioArtifactBytes  = 64 << 20
)

func (k Kind) valid() bool { return k == KindScript || k == KindAudio }

func (k Kind) bound() int64 {
	if k == KindScript {
		return maxScriptArtifactBytes
	}
	return maxAudioArtifactBytes
}

// Manifest binds one accepted artifact to its provider observation and
// charge. It is durable accounting evidence for later native reconciliation,
// not settlement proof, authority or a publication receipt.
type Manifest struct {
	Kind             Kind   `json:"kind"`
	SHA256           string `json:"sha256"`
	SizeBytes        int64  `json:"size_bytes"`
	Model            string `json:"model"`
	GenerationID     string `json:"generation_id"`
	RequestID        string `json:"request_id"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	CostMicroUSD     int64  `json:"cost_micro_usd"`
	CostBasis        string `json:"cost_basis"`
	CreatedAtUTC     string `json:"created_at_utc"`
}

// Store is a content-addressed artifact directory. Durability design:
// payload and manifest are each written to a temporary file in the destination
// directory, fsynced, atomically renamed, and the directory is fsynced, so a
// crash leaves either the previous complete state or the new complete file,
// never a truncated one. A crash between payload and manifest leaves an
// orphaned payload that a repeated Put heals idempotently. Reads verify the
// SHA-256 digest and size before returning bytes. The store detects corruption
// but does not replicate; off-host backup remains an operator obligation.
type Store struct {
	root string
}

// OpenStore creates the root if absent and verifies it is a directory.
func OpenStore(root string) (*Store, error) {
	if root == "" {
		return nil, errors.New("artifact root required")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, errors.New("artifact root is not a directory")
	}
	return &Store{root: root}, nil
}

func (s *Store) dir(kind Kind, digest string) string {
	return filepath.Join(s.root, string(kind), digest[:2])
}

func validDigest(d string) bool {
	if len(d) != sha256.Size*2 {
		return false
	}
	for _, c := range d {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func (m Manifest) validate() error {
	if !m.Kind.valid() || !validDigest(m.SHA256) || m.SizeBytes <= 0 || m.SizeBytes > m.Kind.bound() ||
		!validText(m.Model, maxModelBytes, false) ||
		len(m.GenerationID) > maxModelBytes || len(m.RequestID) > maxModelBytes ||
		!utf8.ValidString(m.GenerationID) || !utf8.ValidString(m.RequestID) ||
		m.PromptTokens < 0 || m.CompletionTokens < 0 || m.CostMicroUSD < 0 ||
		(m.CostBasis != string(BasisActual) && m.CostBasis != string(BasisReserved)) {
		return errors.New("invalid artifact manifest")
	}
	if _, err := time.Parse(time.RFC3339Nano, m.CreatedAtUTC); err != nil {
		return errors.New("invalid artifact timestamp")
	}
	return nil
}

// Put durably stores one non-empty bounded artifact and its manifest. The
// digest and size in the stored manifest are computed from the actual bytes,
// never trusted from the caller. Repeating Put with identical bytes is
// idempotent and heals a missing manifest; existing verified content is never
// overwritten.
func (s *Store) Put(ctx context.Context, kind Kind, data []byte, m Manifest) (digest string, failure error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !kind.valid() || len(data) == 0 || int64(len(data)) > kind.bound() {
		return "", errors.New("invalid artifact bytes")
	}
	sum := sha256.Sum256(data)
	digest = hex.EncodeToString(sum[:])
	m.Kind, m.SHA256, m.SizeBytes = kind, digest, int64(len(data))
	if m.CreatedAtUTC == "" {
		m.CreatedAtUTC = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := m.validate(); err != nil {
		return "", err
	}
	dir := s.dir(kind, digest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	payloadPath := filepath.Join(dir, digest+".bin")
	manifestPath := filepath.Join(dir, digest+".json")
	if existing, err := os.ReadFile(payloadPath); err == nil {
		if sha256.Sum256(existing) != sum {
			return "", errors.New("existing artifact fails digest verification")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else {
		if err := atomicWrite(ctx, dir, payloadPath, data); err != nil {
			return "", err
		}
	}
	// First accepted observation wins: an existing valid manifest for the
	// same digest is preserved, never silently re-attributed.
	if existing, err := os.ReadFile(manifestPath); err == nil {
		var prior Manifest
		if validateStrictJSON(existing) == nil && json.Unmarshal(existing, &prior) == nil &&
			prior.validate() == nil && prior.Kind == kind && prior.SHA256 == digest {
			return digest, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	mb, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	if err := atomicWrite(ctx, dir, manifestPath, mb); err != nil {
		return "", err
	}
	return digest, nil
}

// Get returns verified artifact bytes and the stored manifest. Any digest,
// size or manifest mismatch is refused; corrupted content is never served.
func (s *Store) Get(ctx context.Context, kind Kind, digest string) ([]byte, Manifest, error) {
	if err := ctx.Err(); err != nil {
		return nil, Manifest{}, err
	}
	if !kind.valid() || !validDigest(digest) {
		return nil, Manifest{}, errors.New("invalid artifact reference")
	}
	dir := s.dir(kind, digest)
	mb, err := os.ReadFile(filepath.Join(dir, digest+".json"))
	if err != nil {
		return nil, Manifest{}, err
	}
	var m Manifest
	if validateStrictJSON(mb) != nil || json.Unmarshal(mb, &m) != nil {
		return nil, Manifest{}, errors.New("invalid stored manifest")
	}
	if err := m.validate(); err != nil {
		return nil, Manifest{}, err
	}
	if m.Kind != kind || m.SHA256 != digest {
		return nil, Manifest{}, errors.New("stored manifest does not match reference")
	}
	data, err := os.ReadFile(filepath.Join(dir, digest+".bin"))
	if err != nil {
		return nil, Manifest{}, err
	}
	if int64(len(data)) != m.SizeBytes || int64(len(data)) > kind.bound() {
		return nil, Manifest{}, errors.New("stored artifact size mismatch")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, Manifest{}, errors.New("stored artifact fails digest verification")
	}
	return data, m, nil
}

// atomicWrite writes one file durably: temp file in the destination directory,
// write, fsync, close, rename, then fsync the directory.
func atomicWrite(ctx context.Context, dir, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("artifact directory sync open: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("artifact directory sync: %w", err)
	}
	return nil
}
