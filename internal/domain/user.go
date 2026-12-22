package domain

import (
	"time"

	"github.com/google/uuid"
)

// UserID is its own type so a user cannot be passed where a household or a
// plant is meant.
type UserID uuid.UUID

func (u UserID) String() string { return uuid.UUID(u).String() }

// User is an email address somebody has proved is theirs (SPEC §19). Never log
// the address; the ID is random and may be logged.
type User struct {
	ID        UserID
	Email     string // lower case
	CreatedAt time.Time
}
