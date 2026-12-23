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
// refuse, never serve. The native feed/media closure
// (internal/consumptionresources) is not importable; this is the
// application-owned read against the same declared column contract.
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

// PublishedAudio is one published human audio read: the verified durable mp3
// bytes bound to the manifest accounting evidence and the audio publication
// row fact. It is served only after the audio publication transaction's known
// COMMIT made the row visible; it is not a native feed/media closure response.
// Codec/duration playback acceptance on a device remains a separate gate.
type PublishedAudio struct {
	ResourceID  uuid.UUID
	Workspace   uuid.UUID
	Incarnation uuid.UUID
	Version     int64
	Title       string
	PublishedAt time.Time
	Audio       []byte
	Manifest    provider.Manifest
}

// ReadPublishedAudio serves the application-owned published audio read against
// the declared audio publication-column contract. The same uniform refusal
// applies: missing, foreign-workspace, tombstoned, audio-unpublished or
// content-less rows refuse with ErrUnpublished; corrupted artifact bytes
// refuse, never serve. The script publication must also be visible: audio is
// only ever published after the script it speaks.
func (s *Service) ReadPublishedAudio(ctx context.Context, workspace, resourceID uuid.UUID) (PublishedAudio, error) {
	if ctx == nil || workspace == uuid.Nil || resourceID == uuid.Nil {
		return PublishedAudio{}, ErrInvalid
	}
	var out PublishedAudio
	var tombstone, published, audioPublished sql.NullTime
	var audio sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT id, workspace_id, incarnation, version, title, tombstoned_at, published_at, audio_published_at, audio_sha256
	 FROM public.app_briefing_resources WHERE id=$1 AND workspace_id=$2`, resourceID, workspace).
		Scan(&out.ResourceID, &out.Workspace, &out.Incarnation, &out.Version, &out.Title, &tombstone, &published, &audioPublished, &audio)
	if errors.Is(err, sql.ErrNoRows) {
		return PublishedAudio{}, ErrUnpublished
	}
	if err != nil {
		return PublishedAudio{}, err
	}
	if tombstone.Valid || !published.Valid || !finiteMicro(published.Time) || !audioPublished.Valid || !finiteMicro(audioPublished.Time) || !audio.Valid || audio.String == "" {
		return PublishedAudio{}, ErrUnpublished
	}
	out.PublishedAt = audioPublished.Time.UTC()
	data, manifest, err := s.artifacts.Get(ctx, provider.KindAudio, audio.String)
	if err != nil {
		return PublishedAudio{}, ErrUnpublished
	}
	out.Audio = data
	out.Manifest = manifest
	return out, nil
}

// InboxItem contains publication metadata only. Script and audio reads still
// perform their own workspace and artifact checks.
type InboxItem struct {
	ResourceID       uuid.UUID  `json:"resource_id"`
	Title            string     `json:"title"`
	PublishedAt      time.Time  `json:"published_at"`
	AudioPublishedAt *time.Time `json:"audio_published_at,omitempty"`
	AudioSHA256      string     `json:"audio_sha256,omitempty"`
}

// Inbox returns the newest publications up to the mobile journal's capacity.
func (s *Service) Inbox(ctx context.Context, workspace uuid.UUID) ([]InboxItem, error) {
	if ctx == nil || workspace == uuid.Nil {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,title,published_at,audio_published_at,audio_sha256
 FROM public.app_briefing_resources
 WHERE workspace_id=$1 AND tombstoned_at IS NULL AND published_at IS NOT NULL
 AND script_sha256 ~ '^[0-9a-f]{64}$'
 ORDER BY published_at DESC,id DESC LIMIT 500`, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]InboxItem, 0)
	for rows.Next() {
		var item InboxItem
		var at sql.NullTime
		var digest sql.NullString
		if err := rows.Scan(&item.ResourceID, &item.Title, &item.PublishedAt, &at, &digest); err != nil {
			return nil, err
		}
		if !finiteMicro(item.PublishedAt) {
			return nil, ErrInvalid
		}
		item.PublishedAt = item.PublishedAt.UTC()
		if at.Valid && finiteMicro(at.Time) && digest.Valid && digest.String != "" {
			stamp := at.Time.UTC()
			item.AudioPublishedAt = &stamp
			item.AudioSHA256 = digest.String
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
