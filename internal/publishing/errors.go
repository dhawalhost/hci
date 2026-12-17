package publishing

import (
	"errors"

	"github.com/dhawalhost/hci/internal/identity"
)

var (
	ErrDestinationNotFound = errors.New("destination not found")
	ErrDestinationExists   = errors.New("destination already registered")
	ErrUnknownKind         = errors.New("no adapter for destination kind")
	ErrPublicationNotFound = errors.New("publication not found")
	ErrPublicationExists   = errors.New("asset already has a publication for this destination")
	ErrOperationNotFound   = errors.New("operation not found")
	ErrStateInvalid        = errors.New("operation not allowed in the publication's current state")
	ErrCapability          = errors.New("destination does not support this operation")
	ErrLeaseLost           = errors.New("operation lease lost")
)

// OperationInProgressError: a publication runs one operation at a time.
type OperationInProgressError struct{ OperationID identity.ID }

func (e *OperationInProgressError) Error() string {
	return "another operation is in progress for this publication"
}
