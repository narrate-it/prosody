package operations

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/narrate-it/prosody/backend/provider"
)

// PublishedBriefing is one published human read: the verified durable script
// bytes bound to the manifest accounting evidence and the published row fact.
// It is served only after the publication transaction's known COMMIT made the
// row visible; it is not a native feed/media closure response.
type PublishedBriefing struct {
	ResourceID  uuid.UUID
	Workspace   uuid.UUID
	Incarnation uuid.UUID
	Version     int64
	Title       string
	PublishedAt time.Time
	Script      []byte
	Manifest    provider.Manifest
}

// finiteMicro mirrors the native read-side publication instant admission:
// finite year 1..9999 at whole-microsecond precision, evaluated in UTC.
func finiteMicro(v time.Time) bool {
	if v.IsZero() {
		return false
	}
	v = v.UTC()
	return v.Year() >= 1 && v.Year() <= 9999 && v.Nanosecond()%1000 == 0
}

// ReadPublished serves the application-owned published read against the
// declared publication-column contract. A missing, foreign-workspace,
// tombstoned, unpublished or content-less row refuses uniformly with
// ErrUnpublished without disclosing which case held; corrupted artifact bytes
// refuse, never serve. Audio/media reads are NOT composed: the narrate stage
// that would produce them is blocked at AMOS #563, and the native
// feed/media closure (internal/consumptionresources) is not importable.
func (s *Service) ReadPublished(ctx context.Context, workspace, resourceID uuid.UUID) (PublishedBriefing, error) {
	if ctx == nil || workspace == uuid.Nil || resourceID == uuid.Nil {
		return PublishedBriefing{}, ErrInvalid
	}
	var out PublishedBriefing
	var tombstone, published sql.NullTime
	var script sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT id, workspace_id, incarnation, version, title, tombstoned_at, published_at, script_sha256
	 FROM public.app_briefing_resources WHERE id=$1 AND workspace_id=$2`, resourceID, workspace).
		Scan(&out.ResourceID, &out.Workspace, &out.Incarnation, &out.Version, &out.Title, &tombstone, &published, &script)
	if errors.Is(err, sql.ErrNoRows) {
		return PublishedBriefing{}, ErrUnpublished
	}
	if err != nil {
		return PublishedBriefing{}, err
	}
	if tombstone.Valid || !published.Valid || !finiteMicro(published.Time) || !script.Valid || script.String == "" {
		return PublishedBriefing{}, ErrUnpublished
	}
	out.PublishedAt = published.Time.UTC()
	data, manifest, err := s.artifacts.Get(ctx, provider.KindScript, script.String)
	if err != nil {
		return PublishedBriefing{}, ErrUnpublished
	}
	out.Script = data
	out.Manifest = manifest
	return out, nil
}
