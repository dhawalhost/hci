package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dhawalhost/hci/internal/identity"
	"github.com/dhawalhost/hci/internal/uow"
)

// IngestResult is the stored/replayed result of an import or ingestion.
type IngestResult struct {
	Source          Source             `json:"source"`
	Asset           Asset              `json:"asset"`
	Observation     Observation        `json:"observation"`
	Outcome         ObservationOutcome `json:"outcome"`
	RevisionOutcome RevisionOutcome    `json:"revision_outcome,omitempty"`
	Revision        *Revision          `json:"revision"`
	Conflict        *Conflict          `json:"conflict"`
	RenamedFrom     *string            `json:"renamed_from"`
	Warnings        []ParseWarning     `json:"warnings"`
	Replayed        bool               `json:"-"`
}

type snapshot struct {
	Token      string
	ObservedAt time.Time
	Location   string
	Raw        []byte
	Hash       string
}

func validateSnapshot(token string, observedAt time.Time, location string, raw []byte, lim Limits) (snapshot, error) {
	if token == "" || len(token) > 256 || strings.ContainsAny(token, "\x00\r\n") {
		return snapshot{}, invalid("observed_token", "required, at most 256 characters, no control characters")
	}
	if observedAt.IsZero() {
		return snapshot{}, invalid("observed_at", "required (commit or fetch time reported by the source)")
	}
	if location != "" {
		if utf8.RuneCountInString(location) > 1024 || strings.ContainsRune(location, 0) || strings.HasPrefix(location, "/") {
			return snapshot{}, invalid("location", "must be a repository-relative path of at most 1024 characters")
		}
		for _, seg := range strings.Split(location, "/") {
			if seg == ".." || seg == "" {
				return snapshot{}, invalid("location", "must be normalised (no empty or '..' segments)")
			}
		}
	}
	if len(raw) == 0 {
		return snapshot{}, invalid("content", "required")
	}
	if len(raw) > lim.MaxRawBytes {
		return snapshot{}, invalid("content", fmt.Sprintf("larger than %d bytes", lim.MaxRawBytes))
	}
	return snapshot{Token: token, ObservedAt: observedAt.UTC(), Location: location, Raw: raw, Hash: SourceHash(raw)}, nil
}

func ingestStatus(o ObservationOutcome) int {
	switch o {
	case ObsImported, ObsRevisionCreated:
		return 201
	case ObsUnparseable:
		return 422
	case ObsStale:
		return 409
	default:
		return 200
	}
}

// IngestStatus is the HTTP status stored for, and replayed with, a result.
func (r IngestResult) IngestStatus() int { return ingestStatus(r.Outcome) }

func (s *Service) ingestSourceMetadata(snap snapshot, warns int) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"path": snap.Location, "observed_token": snap.Token,
		"observed_at": snap.ObservedAt.Format(time.RFC3339Nano), "parser_version": MarkdownParserVersion, "warning_count": warns})
	return b
}

// titleFallback keeps parse results consistent between import and later
// ingestions: a document without a title takes its file name.
func titleFallback(doc *CanonicalDocument, location string) {
	if doc.Metadata.Title == "" && location != "" {
		base := path.Base(location)
		doc.Metadata.Title = strings.TrimSuffix(base, path.Ext(base))
	}
}

func ingestMessage(snap snapshot, max int) string {
	t := snap.Token
	if len(t) > 12 {
		t = t[:12]
	}
	m := "ingest " + t
	if snap.Location != "" {
		m += " " + snap.Location
	}
	if r := []rune(m); len(r) > max {
		m = string(r[:max])
	}
	return m
}

func (s *Service) newObservation(ac actorCtx, src Source, snap snapshot, status string, outcome ObservationOutcome, rev *Revision, details map[string]any) Observation {
	d, _ := json.Marshal(details)
	o := Observation{ID: s.IDs.New(), WorkspaceID: ac.ws, SourceID: src.ID, AssetID: src.AssetID, Token: snap.Token,
		SourceHash: snap.Hash, Location: src.Location, ParseStatus: status, Outcome: outcome,
		ParserVersion: MarkdownParserVersion, ObservedAt: snap.ObservedAt, ReceivedAt: ac.now, Details: d}
	if rev != nil {
		o.RevisionID = &rev.ID
	}
	return o
}

// ---- ingestion of a known source ----------------------------------------

type IngestCommand struct {
	WorkspaceID    identity.ID
	Actor          Actor
	RequestID      string
	IdempotencyKey string

	SourceID      identity.ID
	ObservedToken string    // e.g. commit SHA; unique per source
	ObservedAt    time.Time // commit/fetch time reported by the source; orders observations
	Location      string    // current path; differing from the stored one records a rename
	Content       []byte
}

// IngestSnapshot records what a source looked like at one point and, if the
// content changed and the source may write, proposes it through the same write
// path as any other change (no last-write-wins: a diverged head yields a
// sibling revision and a conflict).
func (s *Service) IngestSnapshot(ctx context.Context, cmd IngestCommand) (IngestResult, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor, cmd.IdempotencyKey); err != nil {
		return IngestResult{}, err
	}
	if cmd.SourceID.IsZero() {
		return IngestResult{}, invalid("source_id", "required")
	}
	snap, err := validateSnapshot(cmd.ObservedToken, cmd.ObservedAt, cmd.Location, cmd.Content, s.Limits)
	if err != nil {
		return IngestResult{}, err
	}
	reqHash, err := fingerprint(map[string]any{"op": "ingest", "source": cmd.SourceID, "token": snap.Token,
		"observed_at": snap.ObservedAt.Format(time.RFC3339Nano), "location": snap.Location, "source_hash": snap.Hash})
	if err != nil {
		return IngestResult{}, err
	}
	var res IngestResult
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
		out, err := s.ingestExisting(ctx, tx, ac, cmd.SourceID, snap)
		if err != nil {
			return err
		}
		res = out
		return s.finish(ctx, tx, cmd.WorkspaceID, idemID, res.IngestStatus(), res, res.Source.ID)
	})
	if err != nil {
		return IngestResult{}, err
	}
	return res, nil
}

// ingestExisting locks the source's asset, reloads the source under the lock
// and applies the snapshot. Every cursor/head decision happens under that lock.
func (s *Service) ingestExisting(ctx context.Context, tx uow.Tx, ac actorCtx, sourceID identity.ID, snap snapshot) (IngestResult, error) {
	src, err := s.Sources.Get(ctx, tx, ac.ws, sourceID)
	if err != nil {
		return IngestResult{}, err
	}
	asset, err := s.Assets.GetForUpdate(ctx, tx, ac.ws, src.AssetID)
	if err != nil {
		return IngestResult{}, err
	}
	if src, err = s.Sources.Get(ctx, tx, ac.ws, sourceID); err != nil {
		return IngestResult{}, err
	}
	return s.ingestTx(ctx, tx, ac, src, asset, snap)
}

func (s *Service) ingestTx(ctx context.Context, tx uow.Tx, ac actorCtx, src Source, asset Asset, snap snapshot) (IngestResult, error) {
	res := IngestResult{Source: src, Asset: asset, Warnings: []ParseWarning{}}

	// Natural idempotency: the same (source, token) is observed once.
	if prior, found, err := s.Observations.GetByToken(ctx, tx, ac.ws, src.ID, snap.Token); err != nil {
		return res, err
	} else if found {
		if prior.SourceHash != snap.Hash {
			return res, ErrObservationTokenReuse
		}
		res.Observation, res.Outcome, res.Replayed = prior, prior.Outcome, true
		if prior.RevisionID != nil {
			rev, err := s.Revisions.Get(ctx, ac.ws, src.AssetID, *prior.RevisionID)
			if err != nil {
				return res, err
			}
			res.Revision = &rev
		}
		return res, nil
	}

	// A stale observation must never overwrite a newer one. It is recorded, and
	// changes nothing else.
	if src.LastObservedAt != nil && snap.ObservedAt.Before(*src.LastObservedAt) {
		obs := s.newObservation(ac, src, snap, "not_parsed", ObsStale, nil, map[string]any{
			"newer_than": src.LastObservedAt.Format(time.RFC3339Nano), "cursor_token": src.LastObservedToken})
		if err := s.Observations.Create(ctx, tx, obs); err != nil {
			return res, err
		}
		res.Observation, res.Outcome = obs, ObsStale
		return res, s.emit(ctx, tx, ac, "source.observed", "source", src.ID, map[string]any{
			"observation_id": obs.ID.String(), "token": snap.Token, "outcome": ObsStale, "source_hash": snap.Hash})
	}

	// Path change on the same source is a rename: identity (asset, source) is kept.
	if snap.Location != "" && snap.Location != src.Location {
		if other, ok, err := s.Sources.FindByLocation(ctx, tx, ac.ws, src.Kind, src.Provider, src.ExternalAccount, snap.Location); err != nil {
			return res, err
		} else if ok && other.ID != src.ID {
			return res, ErrLocationInUse
		}
		prev := src.Location
		src.Location = snap.Location
		if prev != "" {
			res.RenamedFrom = &prev
		}
		if err := s.emit(ctx, tx, ac, "source.location_changed", "source", src.ID, map[string]any{
			"from": prev, "to": snap.Location, "via": "ingestion", "token": snap.Token}); err != nil {
			return res, err
		}
	}

	src.LastObservedToken, src.LastObservedAt, src.UpdatedAt = &snap.Token, &snap.ObservedAt, ac.now
	parsed, perr := ParseMarkdown(snap.Raw, s.Limits)
	var pe *ParseError
	var obs Observation
	switch {
	case errors.As(perr, &pe):
		// Preserve the snapshot verbatim; it is unmergeable, never silently dropped.
		obs = s.newObservation(ac, src, snap, "unparseable", ObsUnparseable, nil, map[string]any{"reason": pe.Reason})
		obs.Payload = snap.Raw
		res.Outcome = ObsUnparseable
	case perr != nil:
		return res, perr
	default:
		res.Warnings = append(res.Warnings, parsed.Warnings...)
		details := map[string]any{"warnings": res.Warnings}
		switch {
		case src.LastObservedHash != nil && *src.LastObservedHash == snap.Hash:
			obs = s.newObservation(ac, src, snap, "parsed", ObsUnchanged, nil, details)
			res.Outcome = ObsUnchanged
		case src.Authority == AuthorityReadOnly || !src.WriteEnabled:
			// Observed, but the source holds no write grant: nothing is authored from it,
			// and the hash cursor does not advance so a later grant still imports it.
			obs = s.newObservation(ac, src, snap, "parsed", ObsObservedOnly, nil, details)
			res.Outcome = ObsObservedOnly
		default:
			if src.LastSyncedRevisionID == nil {
				return res, fmt.Errorf("%w: source %s has no synced base revision", ErrParentInvalid, src.ID)
			}
			titleFallback(&parsed.Document, src.Location)
			orig := &OriginalRepresentation{Format: FormatMarkdown, RawBytes: snap.Raw, Frontmatter: parsed.Frontmatter,
				SourceMetadata: s.ingestSourceMetadata(snap, len(parsed.Warnings))}
			msg := ingestMessage(snap, s.Limits.MaxMessageRunes)
			ch, sh, err := s.prepareBody(&orig, parsed.Document, msg)
			if err != nil {
				return res, err
			}
			out, _, err := s.propose(ctx, tx, ac, proposal{AssetID: src.AssetID, SourceID: &src.ID, Base: *src.LastSyncedRevisionID,
				AllowBranch: true, Original: *orig, Doc: parsed.Document, Message: msg, ContentHash: ch, SrcHash: sh}, asset)
			if err != nil {
				return res, err
			}
			res.Asset, res.Revision, res.Conflict, res.RevisionOutcome = out.Asset, &out.Revision, out.Conflict, out.Outcome
			src.LastObservedHash, src.LastSyncedRevisionID = &snap.Hash, &out.Revision.ID
			obs = s.newObservation(ac, src, snap, "parsed", ObsRevisionCreated, &out.Revision, details)
			res.Outcome = ObsRevisionCreated
		}
	}
	if err := s.Observations.Create(ctx, tx, obs); err != nil {
		return res, err
	}
	if err := s.Sources.Update(ctx, tx, src); err != nil {
		return res, err
	}
	res.Source, res.Observation = src, obs
	return res, s.emit(ctx, tx, ac, "source.observed", "source", src.ID, map[string]any{
		"observation_id": obs.ID.String(), "token": snap.Token, "outcome": res.Outcome, "source_hash": snap.Hash,
		"revision_id": optRev(res.Revision), "revision_outcome": res.RevisionOutcome})
}

func optRev(r *Revision) any {
	if r == nil {
		return nil
	}
	return r.ID.String()
}

// ---- import: first sight of a file --------------------------------------

type ImportCommand struct {
	WorkspaceID    identity.ID
	Actor          Actor
	RequestID      string
	IdempotencyKey string

	Provider        string
	ExternalAccount string
	ExternalID      string // client-stable tracking key; the server never derives identity from a path
	Location        string
	ObservedToken   string
	ObservedAt      time.Time
	Content         []byte
	Title           string // optional override
	ContentType     string // default "article"
	Authority       AuthorityMode
	WriteEnabled    bool

	// Identity resolution for content that looks like a renamed file.
	ReplacesSourceID *identity.ID // explicitly the same file as this source
	ForceNew         bool         // explicitly a new file despite matching content
}

// ImportSnapshot ingests a file the platform may not know yet. Known files
// (same external id, or explicitly replaced source) are ingested, never
// duplicated. Unknown content identical to another tracked file is refused as
// ambiguous until the caller says whether it is a rename.
func (s *Service) ImportSnapshot(ctx context.Context, cmd ImportCommand) (IngestResult, error) {
	if err := checkActor(cmd.WorkspaceID, cmd.Actor, cmd.IdempotencyKey); err != nil {
		return IngestResult{}, err
	}
	if cmd.Authority == "" {
		cmd.Authority = AuthorityShared
	}
	if cmd.ContentType == "" {
		cmd.ContentType = "article"
	}
	if err := validateSourceFields(SourceGit, cmd.Provider, cmd.ExternalAccount, cmd.ExternalID, cmd.Location, cmd.Authority, cmd.WriteEnabled); err != nil {
		return IngestResult{}, err
	}
	if cmd.Location == "" {
		return IngestResult{}, invalid("location", "required")
	}
	if !contentTypeRe.MatchString(cmd.ContentType) {
		return IngestResult{}, invalid("content_type", "must match ^[a-z][a-z0-9_]{0,63}$")
	}
	if cmd.ReplacesSourceID != nil && cmd.ForceNew {
		return IngestResult{}, invalid("force_new", "cannot be combined with replaces_source_id")
	}
	snap, err := validateSnapshot(cmd.ObservedToken, cmd.ObservedAt, cmd.Location, cmd.Content, s.Limits)
	if err != nil {
		return IngestResult{}, err
	}
	reqHash, err := fingerprint(map[string]any{"op": "import", "provider": cmd.Provider, "account": cmd.ExternalAccount,
		"external_id": cmd.ExternalID, "token": snap.Token, "observed_at": snap.ObservedAt.Format(time.RFC3339Nano),
		"location": snap.Location, "source_hash": snap.Hash, "title": cmd.Title, "content_type": cmd.ContentType,
		"authority": cmd.Authority, "write": cmd.WriteEnabled, "replaces": optRevID(cmd.ReplacesSourceID), "force_new": cmd.ForceNew})
	if err != nil {
		return IngestResult{}, err
	}
	var res IngestResult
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
		out, err := s.importTx(ctx, tx, ac, cmd, snap)
		if err != nil {
			return err
		}
		res = out
		return s.finish(ctx, tx, cmd.WorkspaceID, idemID, res.IngestStatus(), res, res.Source.ID)
	})
	if err != nil {
		return IngestResult{}, err
	}
	return res, nil
}

func optRevID(id *identity.ID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

func (s *Service) importTx(ctx context.Context, tx uow.Tx, ac actorCtx, cmd ImportCommand, snap snapshot) (IngestResult, error) {
	// 1. Known file: ingest, never duplicate.
	if cmd.ReplacesSourceID != nil {
		target, err := s.Sources.Get(ctx, tx, ac.ws, *cmd.ReplacesSourceID)
		if err != nil {
			return IngestResult{}, err
		}
		if target.Kind != SourceGit || target.Provider != cmd.Provider || target.ExternalAccount != cmd.ExternalAccount {
			return IngestResult{}, ErrSourceNotFound
		}
		return s.ingestExisting(ctx, tx, ac, target.ID, snap)
	}
	if known, ok, err := s.Sources.FindByExternal(ctx, tx, ac.ws, SourceGit, cmd.Provider, cmd.ExternalAccount, cmd.ExternalID); err != nil {
		return IngestResult{}, err
	} else if ok {
		return s.ingestExisting(ctx, tx, ac, known.ID, snap)
	}
	// 2. New identity. Refuse to guess about renames.
	if other, ok, err := s.Sources.FindByLocation(ctx, tx, ac.ws, SourceGit, cmd.Provider, cmd.ExternalAccount, cmd.Location); err != nil {
		return IngestResult{}, err
	} else if ok {
		// A concurrent first import of this same file can commit between the
		// lookup above and this one. That is a known file, not a clash.
		if other.ExternalID == cmd.ExternalID {
			return s.ingestExisting(ctx, tx, ac, other.ID, snap)
		}
		return IngestResult{}, ErrLocationInUse
	}
	if !cmd.ForceNew {
		same, err := s.Sources.FindByHash(ctx, tx, ac.ws, SourceGit, cmd.Provider, cmd.ExternalAccount, snap.Hash)
		if err != nil {
			return IngestResult{}, err
		}
		for _, c := range same {
			if c.ExternalID == cmd.ExternalID { // as above
				return s.ingestExisting(ctx, tx, ac, c.ID, snap)
			}
		}
		if len(same) > 0 {
			amb := &IdentityAmbiguousError{}
			for _, c := range same {
				amb.Candidates = append(amb.Candidates, IdentityCandidate{SourceID: c.ID, AssetID: c.AssetID, Location: c.Location})
			}
			return IngestResult{}, amb
		}
	}
	parsed, perr := ParseMarkdown(snap.Raw, s.Limits)
	var pe *ParseError
	if errors.As(perr, &pe) {
		return IngestResult{}, perr // nothing to attach an observation to yet
	} else if perr != nil {
		return IngestResult{}, perr
	}
	doc := parsed.Document
	titleFallback(&doc, cmd.Location)
	title := strings.TrimSpace(cmd.Title)
	if title == "" {
		title = doc.Metadata.Title
	}
	if utf8.RuneCountInString(title) > s.Limits.MaxTitleRunes {
		return IngestResult{}, invalid("title", "too long")
	}
	orig := &OriginalRepresentation{Format: FormatMarkdown, RawBytes: snap.Raw, Frontmatter: parsed.Frontmatter,
		SourceMetadata: s.ingestSourceMetadata(snap, len(parsed.Warnings))}
	msg := ingestMessage(snap, s.Limits.MaxMessageRunes)
	ch, sh, err := s.prepareBody(&orig, doc, msg)
	if err != nil {
		return IngestResult{}, err
	}
	assetID, revID := s.IDs.New(), s.IDs.New()
	asset := Asset{ID: assetID, WorkspaceID: ac.ws, Type: cmd.ContentType, Title: title, Slug: doc.Metadata.Slug,
		Status: StatusDraft, HeadRevisionID: &revID, Version: 1, CreatedAt: ac.now, UpdatedAt: ac.now}
	rev := Revision{ID: revID, WorkspaceID: ac.ws, AssetID: assetID, Sequence: 1, Parents: []identity.ID{},
		SchemaVersion: doc.SchemaVersion, CanonicalizationVer: CanonicalizationVer, Document: doc, Original: *orig,
		ContentHash: ch, SourceHash: sh, CreatedBy: ac.actor, Message: msg, CreatedAt: ac.now}
	if err := s.Assets.Create(ctx, tx, asset); err != nil {
		return IngestResult{}, err
	}
	if err := s.Revisions.Create(ctx, tx, rev); err != nil {
		return IngestResult{}, err
	}
	src := Source{ID: s.IDs.New(), WorkspaceID: ac.ws, AssetID: assetID, Kind: SourceGit, Provider: cmd.Provider,
		ExternalAccount: cmd.ExternalAccount, ExternalID: cmd.ExternalID, Location: cmd.Location, Authority: cmd.Authority,
		WriteEnabled: cmd.WriteEnabled, LastObservedHash: &snap.Hash, LastObservedAt: &snap.ObservedAt,
		LastObservedToken: &snap.Token, LastSyncedRevisionID: &revID, CreatedAt: ac.now, UpdatedAt: ac.now}
	if err := s.Sources.Create(ctx, tx, src); err != nil {
		return IngestResult{}, err
	}
	obs := s.newObservation(ac, src, snap, "parsed", ObsImported, &rev, map[string]any{"warnings": parsed.Warnings})
	if err := s.Observations.Create(ctx, tx, obs); err != nil {
		return IngestResult{}, err
	}
	for _, e := range []struct {
		action, rtype string
		id            identity.ID
		md            map[string]any
	}{
		{"asset.created", "asset", assetID, map[string]any{"content_type": asset.Type, "via": "import"}},
		{"revision.created", "revision", revID, map[string]any{"asset_id": assetID.String(), "sequence": 1,
			"outcome": OutcomeHeadAdvanced, "content_hash": ch, "source_hash": sh, "source_id": src.ID.String()}},
		{"source.registered", "source", src.ID, map[string]any{"asset_id": assetID.String(), "kind": src.Kind,
			"provider": src.Provider, "authority": src.Authority, "write_enabled": src.WriteEnabled, "via": "import"}},
		{"source.observed", "source", src.ID, map[string]any{"observation_id": obs.ID.String(), "token": snap.Token,
			"outcome": ObsImported, "source_hash": snap.Hash, "revision_id": revID.String()}},
	} {
		if err := s.emit(ctx, tx, ac, e.action, e.rtype, e.id, e.md); err != nil {
			return IngestResult{}, err
		}
	}
	ws := parsed.Warnings
	if ws == nil {
		ws = []ParseWarning{}
	}
	return IngestResult{Source: src, Asset: asset, Observation: obs, Outcome: ObsImported, RevisionOutcome: OutcomeHeadAdvanced,
		Revision: &rev, Warnings: ws}, nil
}

// ---- reads ---------------------------------------------------------------

type ObservationPage struct {
	Items      []Observation
	NextCursor string
}

func (s *Service) GetSource(ctx context.Context, ws, sourceID identity.ID) (Source, error) {
	return s.Sources.Get(ctx, nil, ws, sourceID)
}

func (s *Service) ListObservations(ctx context.Context, ws, sourceID identity.ID, cursor string, limit int) (ObservationPage, error) {
	if _, err := s.Sources.Get(ctx, nil, ws, sourceID); err != nil {
		return ObservationPage{}, err
	}
	after := ""
	if cursor != "" {
		id, err := identity.Parse(cursor)
		if err != nil {
			return ObservationPage{}, ErrInvalidCursor
		}
		after = id.String()
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	items, err := s.Observations.List(ctx, ws, sourceID, after, limit+1)
	if err != nil {
		return ObservationPage{}, err
	}
	pg := ObservationPage{Items: items}
	if len(items) > limit {
		pg.Items = items[:limit]
		pg.NextCursor = items[limit-1].ID.String()
	}
	return pg, nil
}
