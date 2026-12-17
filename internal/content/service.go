package content

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/audit"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// Service implements the M1 content use cases. All state changes of one
// command happen in one transaction.
type Service struct {
	UoW          uow.UnitOfWork
	Assets       AssetRepository
	Revisions    RevisionRepository
	Sources      SourceRepository
	Conflicts    ConflictRepository
	Observations ObservationRepository
	Audit        audit.Recorder
	Idem         idempotency.Store
	IDs          *identity.Generator
	Clock        func() time.Time
	Limits       Limits
}

type CreateAssetCommand struct {
	WorkspaceID    identity.ID // from authenticated context
	Actor          Actor       // from authenticated context
	RequestID      string
	IdempotencyKey string

	ContentType string
	Title       string
	Slug        string
	Original    *OriginalRepresentation // nil => native, no raw bytes
	Document    CanonicalDocument
	Message     string
}

type RevisionOutcome string

const OutcomeHeadAdvanced RevisionOutcome = "head_advanced"

type CreateAssetResult struct {
	Asset    Asset           `json:"asset"`
	Revision Revision        `json:"revision"`
	Outcome  RevisionOutcome `json:"outcome"`
	Replayed bool            `json:"-"`
}

const createAssetStatus = 201

// CreateAsset atomically creates the asset, its parentless initial revision,
// the head pointer, audit events and the idempotency response.
func (s *Service) CreateAsset(ctx context.Context, cmd CreateAssetCommand) (CreateAssetResult, error) {
	if err := s.validateCreate(&cmd); err != nil {
		return CreateAssetResult{}, err
	}
	contentHash, err := ContentHash(cmd.Document, CanonicalizationVer)
	if err != nil {
		return CreateAssetResult{}, invalid("document", err.Error())
	}
	var srcHash *string
	if len(cmd.Original.RawBytes) > 0 {
		h := SourceHash(cmd.Original.RawBytes)
		srcHash = &h
	}
	reqHash, err := createRequestHash(cmd, contentHash, srcHash)
	if err != nil {
		return CreateAssetResult{}, invalid("request", err.Error())
	}

	now := s.Clock().UTC()
	var res CreateAssetResult
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		idemID := s.IDs.New()
		existing, claimed, err := s.Idem.Begin(ctx, tx, idempotency.Record{
			ID: idemID, WorkspaceID: cmd.WorkspaceID, ActorID: cmd.Actor.ID,
			Key: cmd.IdempotencyKey, RequestHash: reqHash, ExpiresAt: now.Add(idempotency.DefaultTTL),
		}, now)
		if err != nil {
			return err
		}
		if !claimed {
			if existing.RequestHash != reqHash {
				return idempotency.ErrKeyReused
			}
			if err := json.Unmarshal(existing.ResponseBody, &res); err != nil {
				return fmt.Errorf("decode stored idempotent response: %w", err)
			}
			res.Replayed = true
			return nil
		}

		assetID, revID := s.IDs.New(), s.IDs.New()
		asset := Asset{
			ID: assetID, WorkspaceID: cmd.WorkspaceID, Type: cmd.ContentType, Title: cmd.Title,
			Slug: cmd.Slug, Status: StatusDraft, HeadRevisionID: &revID, Version: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		rev := Revision{
			ID: revID, WorkspaceID: cmd.WorkspaceID, AssetID: assetID, Sequence: 1,
			Parents: []identity.ID{}, SchemaVersion: cmd.Document.SchemaVersion,
			CanonicalizationVer: CanonicalizationVer, Document: cmd.Document, Original: *cmd.Original,
			ContentHash: contentHash, SourceHash: srcHash, CreatedBy: cmd.Actor,
			Message: cmd.Message, CreatedAt: now,
		}
		if err := ValidateParents(KindInitial, nil); err != nil {
			return err
		}
		if err := s.Assets.Create(ctx, tx, asset); err != nil {
			return err
		}
		if err := s.Revisions.Create(ctx, tx, rev); err != nil {
			return err
		}
		for _, ev := range []audit.Event{
			s.event(cmd, now, "asset.created", "asset", assetID, map[string]any{"content_type": asset.Type}),
			s.event(cmd, now, "revision.created", "revision", revID, map[string]any{
				"asset_id": assetID.String(), "sequence": 1, "outcome": OutcomeHeadAdvanced,
				"content_hash": contentHash, "source_hash": srcHash,
			}),
		} {
			if err := s.Audit.Record(ctx, tx, ev); err != nil {
				return err
			}
		}
		res = CreateAssetResult{Asset: asset, Revision: rev, Outcome: OutcomeHeadAdvanced}
		body, err := json.Marshal(res)
		if err != nil {
			return err
		}
		return s.Idem.Complete(ctx, tx, cmd.WorkspaceID, idemID, createAssetStatus, body, assetID)
	})
	if err != nil {
		return CreateAssetResult{}, err
	}
	return res, nil
}

func (s *Service) event(cmd CreateAssetCommand, now time.Time, action, rtype string, rid identity.ID, md map[string]any) audit.Event {
	b, _ := json.Marshal(md)
	return audit.Event{
		ID: s.IDs.New(), WorkspaceID: cmd.WorkspaceID, ActorType: cmd.Actor.Type, ActorID: cmd.Actor.ID,
		Action: action, ResourceType: rtype, ResourceID: rid, RequestID: cmd.RequestID, Metadata: b, CreatedAt: now,
	}
}

func (s *Service) validateCreate(cmd *CreateAssetCommand) error {
	lim := s.Limits
	if cmd.WorkspaceID.IsZero() || cmd.Actor.ID == "" || cmd.Actor.Type == "" {
		return errors.New("content: workspace and actor must come from authenticated context")
	}
	if cmd.IdempotencyKey == "" {
		return invalid("Idempotency-Key", "required")
	}
	if !contentTypeRe.MatchString(cmd.ContentType) {
		return invalid("content_type", "must match ^[a-z][a-z0-9_]{0,63}$")
	}
	t := strings.TrimSpace(cmd.Title)
	if t == "" || utf8.RuneCountInString(t) > lim.MaxTitleRunes {
		return invalid("title", fmt.Sprintf("required, at most %d characters", lim.MaxTitleRunes))
	}
	cmd.Title = t
	if cmd.Slug != "" && !validSlug(cmd.Slug) {
		return invalid("slug", "must be lowercase letters, digits and hyphens")
	}
	if utf8.RuneCountInString(cmd.Message) > lim.MaxMessageRunes {
		return invalid("message", "too long")
	}
	if cmd.Original == nil {
		cmd.Original = &OriginalRepresentation{Format: FormatNative}
	}
	if err := validateOriginal(*cmd.Original, lim); err != nil {
		return err
	}
	return ValidateDocument(cmd.Document, lim)
}

func createRequestHash(cmd CreateAssetCommand, contentHash string, srcHash *string) (string, error) {
	fp := struct {
		ContentType    string  `json:"content_type"`
		Title          string  `json:"title"`
		Slug           string  `json:"slug"`
		Format         string  `json:"format"`
		SourceHash     *string `json:"source_hash"`
		Frontmatter    string  `json:"frontmatter"`
		SourceMetadata string  `json:"source_metadata"`
		ContentHash    string  `json:"content_hash"`
		Message        string  `json:"message"`
	}{cmd.ContentType, cmd.Title, cmd.Slug, string(cmd.Original.Format), srcHash, "", "", contentHash, cmd.Message}
	for _, f := range []struct {
		raw json.RawMessage
		dst *string
	}{{cmd.Original.Frontmatter, &fp.Frontmatter}, {cmd.Original.SourceMetadata, &fp.SourceMetadata}} {
		if len(bytes.TrimSpace(f.raw)) == 0 {
			continue
		}
		var b bytes.Buffer
		if err := writeRaw(&b, f.raw, false); err != nil {
			return "", err
		}
		*f.dst = b.String()
	}
	b, err := json.Marshal(fp)
	if err != nil {
		return "", err
	}
	return SourceHash(b), nil
}

// ListAssets returns the most recently updated assets.
func (s *Service) ListAssets(ctx context.Context, workspaceID identity.ID, limit int) ([]Asset, error) {
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	return s.Assets.List(ctx, workspaceID, limit)
}

func (s *Service) GetAsset(ctx context.Context, workspaceID, assetID identity.ID) (Asset, error) {
	return s.Assets.Get(ctx, workspaceID, assetID)
}

func (s *Service) GetRevision(ctx context.Context, workspaceID, assetID, revisionID identity.ID) (Revision, error) {
	return s.Revisions.Get(ctx, workspaceID, assetID, revisionID)
}

type Page struct {
	Items      []RevisionSummary
	NextCursor string
}

const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// ListRevisions pages revisions of an asset by ascending per-asset sequence.
// The cursor is opaque; it encodes the last sequence returned, so paging is
// stable under concurrent inserts.
func (s *Service) ListRevisions(ctx context.Context, workspaceID, assetID identity.ID, cursor string, limit int) (Page, error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}
	after, err := decodeCursor(cursor)
	if err != nil {
		return Page{}, err
	}
	if _, err := s.Assets.Get(ctx, workspaceID, assetID); err != nil {
		return Page{}, err
	}
	items, err := s.Revisions.List(ctx, workspaceID, assetID, after, limit+1)
	if err != nil {
		return Page{}, err
	}
	p := Page{Items: items}
	if len(items) > limit {
		p.Items = items[:limit]
		p.NextCursor = encodeCursor(items[limit-1].Sequence)
	}
	return p, nil
}

func encodeCursor(seq int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte("s:" + strconv.FormatInt(seq, 10)))
}

func decodeCursor(c string) (int64, error) {
	if c == "" {
		return 0, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || !strings.HasPrefix(string(b), "s:") {
		return 0, ErrInvalidCursor
	}
	n, err := strconv.ParseInt(string(b[2:]), 10, 64)
	if err != nil || n < 0 {
		return 0, ErrInvalidCursor
	}
	return n, nil
}
