package tools

import (
	"crypto/sha256"
	"encoding/json"
	"errors"

	"example.org/auguard/internal/events"
)

type MarkReviewedArgs struct {
	EventID        string `json:"event_id"`
	ResolutionCode string `json:"resolution_code"`
}

func (args MarkReviewedArgs) Digest() ([sha256.Size]byte, error) {
	if !events.ValidID(args.EventID) {
		return [sha256.Size]byte{}, errors.New("invalid event_id")
	}
	switch args.ResolutionCode {
	case "investigated", "false_positive", "follow_up":
	default:
		return [sha256.Size]byte{}, errors.New("invalid resolution_code")
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(append([]byte("au_guard/mark_reviewed/v1\n"), raw...)), nil
}

type ReviewEntry struct {
	EventID        string `json:"event_id"`
	ActorID        string `json:"actor_id"`
	ResolutionCode string `json:"resolution_code"`
	ApprovalID     string `json:"approval_id"`
}
