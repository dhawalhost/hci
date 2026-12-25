package publishing

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/dhawalhost/hci/internal/identity"
)

// DeliverCommand asks for a post to stand at a destination, or not to.
type DeliverCommand struct {
	WorkspaceID    identity.ID
	Actor          Actor
	RequestID      string
	IdempotencyKey string
	AssetID        identity.ID
	RevisionID     identity.ID
	DestinationID  identity.ID
	Down           bool // take it down
}

// Deliver works out the operation that gets a post there: the first copy, a
// change of it, or taking it down. It is for callers that know what they want
// and not how the copy stands now; the editor, which does, says it exactly.
func (s *Service) Deliver(ctx context.Context, cmd DeliverCommand) (EnqueueResult, error) {
	var none EnqueueResult
	if cmd.Actor.Type == ActorAgent { // before anything is written
		return none, ErrApprovalRequired
	}
	all, err := s.ListDestinations(ctx, cmd.WorkspaceID)
	if err != nil {
		return none, err
	}
	var to Destination
	for _, d := range all {
		if d.ID == cmd.DestinationID {
			to = d
		}
	}
	if to.ID.IsZero() {
		return none, ErrDestinationNotFound
	}
	pubs, err := s.ListPublications(ctx, cmd.WorkspaceID, cmd.AssetID)
	if err != nil {
		return none, err
	}
	var pub Publication
	original := "" // where the post lives, for a copy to point at
	for _, p := range pubs {
		if p.DestinationID == to.ID {
			pub = p
		}
		if strings.HasPrefix(p.RemoteURL, "https://") && p.RemoteURL == p.CanonicalURL && p.Status == StatusPublished {
			original = p.RemoteURL
		}
	}
	op := EnqueueCommand{WorkspaceID: cmd.WorkspaceID, Actor: cmd.Actor, RequestID: cmd.RequestID, IdempotencyKey: cmd.IdempotencyKey}
	switch {
	case cmd.Down && pub.RemoteContentID == "":
		return none, ErrPublicationNotFound
	case cmd.Down:
		op.Type = OpDelete
	case pub.RemoteContentID == "":
		op.Type, op.DesiredRevisionID = OpCreate, &cmd.RevisionID
	default:
		op.Type, op.DesiredRevisionID = OpUpdate, &cmd.RevisionID
	}
	if pub.ID.IsZero() {
		var caps Capabilities
		_ = json.Unmarshal(to.Capabilities, &caps)
		if !caps.CanonicalURL {
			original = ""
		}
		if pub, err = s.CreatePublication(ctx, CreatePublicationCommand{WorkspaceID: cmd.WorkspaceID, Actor: cmd.Actor, RequestID: cmd.RequestID,
			AssetID: cmd.AssetID, DestinationID: to.ID, CanonicalURL: original}); err != nil {
			return none, err
		}
	}
	op.PublicationID = pub.ID
	return s.EnqueueOperation(ctx, op)
}
