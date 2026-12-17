package content

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/audit"
	"github.com/dhawalhost/hci/internal/idempotency"
	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// Revision outcomes (spec §4).
const (
	OutcomeBranchCreated   RevisionOutcome = "branch_created"
	OutcomeConflictDetect  RevisionOutcome = "conflict_detected"
	OutcomeMerged          RevisionOutcome = "merged"
	statusRevisionCreated                  = 201
	statusRevisionConflict                 = 409
)

// RevisionResult is the stored/replayed result of a proposal or merge.
type RevisionResult struct {
	Asset    Asset           `json:"asset"`
	Revision Revision        `json:"revision"`
	Outcome  RevisionOutcome `json:"outcome"`
	Conflict *Conflict       `json:"conflict"`
	Replayed bool            `json:"-"`
}

// ---- shared helpers ------------------------------------------------------

func fingerprint(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return SourceHash(b), nil
}

func canonRawString(raw json.RawMessage) (string, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", nil
	}
	var b bytes.Buffer
	if err := writeRaw(&b, raw, false); err != nil {
		return "", err
	}
	return b.String(), nil
}

// claim registers the idempotency key inside tx. replayed=true means out was
// filled from the stored response and the caller must do nothing else.
func (s *Service) claim(ctx context.Context, tx uow.Tx, ws identity.ID, actor Actor, key, reqHash string, now time.Time, out any) (replayed bool, idemID identity.ID, err error) {
	idemID = s.IDs.New()
	existing, claimed, err := s.Idem.Begin(ctx, tx, idempotency.Record{
		ID: idemID, WorkspaceID: ws, ActorID: actor.ID, Key: key, RequestHash: reqHash,
		ExpiresAt: now.Add(idempotency.DefaultTTL),
	}, now)
	if err != nil {
		return false, idemID, err
	}
	if claimed {
		return false, idemID, nil
	}
	if existing.RequestHash != reqHash {
		return false, idemID, idempotency.ErrKeyReused
	}
	if err := json.Unmarshal(existing.ResponseBody, out); err != nil {
		return false, idemID, fmt.Errorf("decode stored idempotent response: %w", err)
	}
	return true, idemID, nil
}

func (s *Service) finish(ctx context.Context, tx uow.Tx, ws, idemID identity.ID, status int, out any, resource identity.ID) error {
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return s.Idem.Complete(ctx, tx, ws, idemID, status, body, resource)
}

type actorCtx struct {
	ws        identity.ID
	actor     Actor
	requestID string
	now       time.Time
}

func (s *Service) emit(ctx context.Context, tx uow.Tx, a actorCtx, action, rtype string, rid identity.ID, md map[string]any) error {
	b, err := json.Marshal(md)
	if err != nil {
		return err
	}
	return s.Audit.Record(ctx, tx, audit.Event{
		ID: s.IDs.New(), WorkspaceID: a.ws, ActorType: a.actor.Type, ActorID: a.actor.ID, Action: action,
		ResourceType: rtype, ResourceID: rid, RequestID: a.requestID, Metadata: b, CreatedAt: a.now,
	})
}

// prepareBody validates original+document+message and computes both hashes.
func (s *Service) prepareBody(o **OriginalRepresentation, doc CanonicalDocument, message string) (contentHash string, srcHash *string, err error) {
	lim := s.Limits
	if utf8.RuneCountInString(message) > lim.MaxMessageRunes {
		return "", nil, invalid("message", "too long")
	}
	if *o == nil {
		*o = &OriginalRepresentation{Format: FormatNative}
	}
	if err := validateOriginal(**o, lim); err != nil {
		return "", nil, err
	}
	if err := ValidateDocument(doc, lim); err != nil {
		return "", nil, err
	}
	if contentHash, err = ContentHash(doc, CanonicalizationVer); err != nil {
		return "", nil, invalid("document", err.Error())
	}
	if len((*o).RawBytes) > 0 {
		h := SourceHash((*o).RawBytes)
		srcHash = &h
	}
	return contentHash, srcHash, nil
}

func (s *Service) newRevision(a actorCtx, assetID identity.ID, seq int64, parents []identity.ID, doc CanonicalDocument,
	o OriginalRepresentation, contentHash string, srcHash *string, message string) Revision {
	return Revision{
		ID: s.IDs.New(), WorkspaceID: a.ws, AssetID: assetID, Sequence: seq, Parents: parents,
		SchemaVersion: doc.SchemaVersion, CanonicalizationVer: CanonicalizationVer, Document: doc, Original: o,
		ContentHash: contentHash, SourceHash: srcHash, CreatedBy: a.actor, Message: message, CreatedAt: a.now,
	}
}

func checkActor(ws identity.ID, actor Actor, key string) error {
	if ws.IsZero() || actor.ID == "" || actor.Type == "" {
		return errors.New("content: workspace and actor must come from authenticated context")
	}
	if key == "" {
		return invalid("Idempotency-Key", "required")
	}
	return nil
}

// ---- propose revision ----------------------------------------------------

type CreateRevisionCommand struct {
	WorkspaceID    identity.ID // from authenticated context
	Actor          Actor       // from authenticated context
	RequestID      string
	IdempotencyKey string

	AssetID        identity.ID
	SourceID       *identity.ID
	BaseRevisionID identity.ID // explicit; never inferred from the head
	AllowBranch    bool
	Original       *OriginalRepresentation
	Document       CanonicalDocument
	Message        string
}

// CreateRevision proposes a change against an explicit base revision (spec §4).
// If base is the head the head advances. Otherwise the revision is kept as a
// sibling and a conflict is recorded; the head never moves (no last-write-wins).
func (s *Service) CreateRevision(ctx context.Context, cmd CreateRevisionCommand) (RevisionResult, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor, cmd.IdempotencyKey); err != nil {
		return RevisionResult{}, err
	}
	if cmd.AssetID.IsZero() || cmd.BaseRevisionID.IsZero() {
		return RevisionResult{}, invalid("base_revision_id", "required")
	}
	contentHash, srcHash, err := s.prepareBody(&cmd.Original, cmd.Document, cmd.Message)
	if err != nil {
		return RevisionResult{}, err
	}
	fm, err1 := canonRawString(cmd.Original.Frontmatter)
	sm, err2 := canonRawString(cmd.Original.SourceMetadata)
	if err := errors.Join(err1, err2); err != nil {
		return RevisionResult{}, invalid("original", err.Error())
	}
	var srcID string
	if cmd.SourceID != nil {
		srcID = cmd.SourceID.String()
	}
	reqHash, err := fingerprint(map[string]any{
		"op": "propose", "asset": cmd.AssetID, "base": cmd.BaseRevisionID, "allow_branch": cmd.AllowBranch,
		"source": srcID, "format": cmd.Original.Format, "source_hash": srcHash, "frontmatter": fm,
		"source_metadata": sm, "content_hash": contentHash, "message": cmd.Message,
	})
	if err != nil {
		return RevisionResult{}, err
	}

	var res RevisionResult
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		ac := actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}
		replayed, idemID, err := s.claim(ctx, tx, cmd.WorkspaceID, cmd.Actor, cmd.IdempotencyKey, reqHash, now, &res)
		if err != nil {
			return err
		}
		if replayed {
			res.Replayed = true
			return nil
		}

		// 1. Serialise all head/sequence decisions for this asset.
		asset, err := s.Assets.GetForUpdate(ctx, tx, cmd.WorkspaceID, cmd.AssetID)
		if err != nil {
			return err
		}
		out, status, err := s.propose(ctx, tx, ac, proposal{
			AssetID: cmd.AssetID, SourceID: cmd.SourceID, Base: cmd.BaseRevisionID, AllowBranch: cmd.AllowBranch,
			Original: *cmd.Original, Doc: cmd.Document, Message: cmd.Message, ContentHash: contentHash, SrcHash: srcHash,
		}, asset)
		if err != nil {
			return err
		}
		rev := out.Revision
		res = out
		return s.finish(ctx, tx, cmd.WorkspaceID, idemID, status, res, rev.ID)
	})
	if err != nil {
		return RevisionResult{}, err
	}
	return res, nil
}

type proposal struct {
	AssetID     identity.ID
	SourceID    *identity.ID
	Base        identity.ID
	AllowBranch bool
	Original    OriginalRepresentation
	Doc         CanonicalDocument
	Message     string
	ContentHash string
	SrcHash     *string
}

// propose is the shared write path for proposals and ingestion. The caller holds
// the asset row lock (asset is the locked row) and owns the transaction.
func (s *Service) propose(ctx context.Context, tx uow.Tx, ac actorCtx, p proposal, asset Asset) (RevisionResult, int, error) {
	now := ac.now
	var srcID string
	if p.SourceID != nil {
		srcID = p.SourceID.String()
	}
	// 2. Source write grant.
	if p.SourceID != nil {
		src, err := s.Sources.Get(ctx, tx, ac.ws, *p.SourceID)
		if err != nil {
			return RevisionResult{}, 0, err
		}
		if src.AssetID != p.AssetID {
			return RevisionResult{}, 0, ErrSourceNotFound // never reveal a source bound to another asset
		}
		if src.Authority == AuthorityReadOnly {
			return RevisionResult{}, 0, ErrSourceReadOnly
		}
		if !src.WriteEnabled {
			return RevisionResult{}, 0, ErrSourceWriteNotGranted
		}
	}
	// 3. Base must belong to this asset.
	if ok, err := s.Revisions.ExistsAll(ctx, tx, ac.ws, p.AssetID, []identity.ID{p.Base}); err != nil {
		return RevisionResult{}, 0, err
	} else if !ok {
		return RevisionResult{}, 0, fmt.Errorf("%w: base revision %s is not a revision of this asset", ErrParentInvalid, p.Base)
	}
	if err := ValidateParents(KindNormal, []string{p.Base.String()}); err != nil {
		return RevisionResult{}, 0, err
	}
	seq, err := s.Revisions.NextSequence(ctx, tx, p.AssetID)
	if err != nil {
		return RevisionResult{}, 0, err
	}
	rev := s.newRevision(ac, p.AssetID, seq, []identity.ID{p.Base}, p.Doc, p.Original,
		p.ContentHash, p.SrcHash, p.Message)
	if err := s.Revisions.Create(ctx, tx, rev); err != nil {
		return RevisionResult{}, 0, err
	}

	out := RevisionResult{Asset: asset, Revision: rev}
	status := statusRevisionCreated
	if asset.HeadRevisionID != nil && *asset.HeadRevisionID == p.Base {
		if err := s.Assets.UpdateHead(ctx, tx, ac.ws, p.AssetID, asset.Version, rev.ID, now); err != nil {
			return RevisionResult{}, 0, err
		}
		out.Asset.HeadRevisionID, out.Asset.Version, out.Asset.UpdatedAt = &rev.ID, asset.Version+1, now
		out.Outcome = OutcomeHeadAdvanced
	} else {
		c := Conflict{
			ID: s.IDs.New(), WorkspaceID: ac.ws, AssetID: p.AssetID, BaseRevisionID: p.Base,
			CandidateRevisionID: rev.ID, CompetingRevisionID: asset.HeadRevisionID, SourceID: p.SourceID,
			Status: ConflictOpen, DetectedAt: now,
		}
		if err := s.Conflicts.Create(ctx, tx, c); err != nil {
			return RevisionResult{}, 0, err
		}
		out.Conflict = &c
		if p.AllowBranch {
			out.Outcome = OutcomeBranchCreated
		} else {
			out.Outcome, status = OutcomeConflictDetect, statusRevisionConflict
		}
		if err := s.emit(ctx, tx, ac, "conflict.detected", "conflict", c.ID, map[string]any{
			"asset_id": p.AssetID.String(), "base": p.Base.String(), "candidate": rev.ID.String(),
			"competing": asset.HeadRevisionID.String(), "branch_allowed": p.AllowBranch,
		}); err != nil {
			return RevisionResult{}, 0, err
		}
	}
	if err := s.emit(ctx, tx, ac, "revision.created", "revision", rev.ID, map[string]any{
		"asset_id": p.AssetID.String(), "sequence": seq, "outcome": out.Outcome, "base": p.Base.String(),
		"content_hash": p.ContentHash, "source_hash": p.SrcHash, "source_id": srcID,
		"head_after": out.Asset.HeadRevisionID.String(),
	}); err != nil {
		return RevisionResult{}, 0, err
	}
	return out, status, nil
}

// ---- explicit merge ------------------------------------------------------

type CreateMergeRevisionCommand struct {
	WorkspaceID    identity.ID
	Actor          Actor
	RequestID      string
	IdempotencyKey string

	AssetID           identity.ID
	ParentRevisionIDs []identity.ID
	ExpectedHeadID    identity.ID
	Original          *OriginalRepresentation
	Document          CanonicalDocument // fully resolved by the caller; no automatic merge
	Message           string
}

// CreateMergeRevision creates a multi-parent revision and advances the head, but
// only if the head is still the one the caller prepared the merge against.
// The merge must descend from the expected head so no head lineage is dropped.
func (s *Service) CreateMergeRevision(ctx context.Context, cmd CreateMergeRevisionCommand) (RevisionResult, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor, cmd.IdempotencyKey); err != nil {
		return RevisionResult{}, err
	}
	if cmd.AssetID.IsZero() || cmd.ExpectedHeadID.IsZero() {
		return RevisionResult{}, invalid("expected_head_revision_id", "required")
	}
	parents := append([]identity.ID(nil), cmd.ParentRevisionIDs...)
	sort.Slice(parents, func(i, j int) bool { return parents[i].String() < parents[j].String() })
	pstr := make([]string, len(parents))
	for i, p := range parents {
		pstr[i] = p.String()
	}
	if err := ValidateParents(KindMerge, pstr); err != nil {
		return RevisionResult{}, err
	}
	contentHash, srcHash, err := s.prepareBody(&cmd.Original, cmd.Document, cmd.Message)
	if err != nil {
		return RevisionResult{}, err
	}
	fm, err1 := canonRawString(cmd.Original.Frontmatter)
	sm, err2 := canonRawString(cmd.Original.SourceMetadata)
	if err := errors.Join(err1, err2); err != nil {
		return RevisionResult{}, invalid("original", err.Error())
	}
	reqHash, err := fingerprint(map[string]any{
		"op": "merge", "asset": cmd.AssetID, "parents": pstr, "expected_head": cmd.ExpectedHeadID,
		"format": cmd.Original.Format, "source_hash": srcHash, "frontmatter": fm, "source_metadata": sm,
		"content_hash": contentHash, "message": cmd.Message,
	})
	if err != nil {
		return RevisionResult{}, err
	}

	var res RevisionResult
	err = s.UoW.WithinTransaction(ctx, func(ctx context.Context, tx uow.Tx) error {
		now := s.Clock().UTC()
		ac := actorCtx{cmd.WorkspaceID, cmd.Actor, cmd.RequestID, now}
		replayed, idemID, err := s.claim(ctx, tx, cmd.WorkspaceID, cmd.Actor, cmd.IdempotencyKey, reqHash, now, &res)
		if err != nil {
			return err
		}
		if replayed {
			res.Replayed = true
			return nil
		}
		asset, err := s.Assets.GetForUpdate(ctx, tx, cmd.WorkspaceID, cmd.AssetID)
		if err != nil {
			return err
		}
		if asset.HeadRevisionID == nil || *asset.HeadRevisionID != cmd.ExpectedHeadID {
			cur := identity.ID{}
			if asset.HeadRevisionID != nil {
				cur = *asset.HeadRevisionID
			}
			return &HeadMovedError{Current: cur}
		}
		if ok, err := s.Revisions.ExistsAll(ctx, tx, cmd.WorkspaceID, cmd.AssetID, parents); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: every parent must be a revision of this asset", ErrParentInvalid)
		}
		descends := false
		for _, p := range parents {
			if p == cmd.ExpectedHeadID {
				descends = true
				break
			}
			if ok, err := s.Revisions.IsAncestor(ctx, tx, cmd.WorkspaceID, cmd.AssetID, cmd.ExpectedHeadID, p); err != nil {
				return err
			} else if ok {
				descends = true
				break
			}
		}
		if !descends {
			return ErrMergeExcludesHead
		}
		seq, err := s.Revisions.NextSequence(ctx, tx, cmd.AssetID)
		if err != nil {
			return err
		}
		rev := s.newRevision(ac, cmd.AssetID, seq, parents, cmd.Document, *cmd.Original, contentHash, srcHash, cmd.Message)
		if err := s.Revisions.Create(ctx, tx, rev); err != nil {
			return err
		}
		if err := s.Assets.UpdateHead(ctx, tx, cmd.WorkspaceID, cmd.AssetID, asset.Version, rev.ID, now); err != nil {
			return err
		}
		asset.HeadRevisionID, asset.Version, asset.UpdatedAt = &rev.ID, asset.Version+1, now
		if err := s.emit(ctx, tx, ac, "revision.merged", "revision", rev.ID, map[string]any{
			"asset_id": cmd.AssetID.String(), "sequence": seq, "parents": pstr, "previous_head": cmd.ExpectedHeadID.String(),
			"content_hash": contentHash, "source_hash": srcHash,
		}); err != nil {
			return err
		}
		res = RevisionResult{Asset: asset, Revision: rev, Outcome: OutcomeMerged}
		return s.finish(ctx, tx, cmd.WorkspaceID, idemID, statusRevisionCreated, res, rev.ID)
	})
	if err != nil {
		return RevisionResult{}, err
	}
	return res, nil
}
