package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"example.org/auguard/internal/events"
	"example.org/auguard/internal/strictjson"
)

type MarkReviewedArgs struct {
	EventID        string `json:"event_id"`
	ResolutionCode string `json:"resolution_code"`
}

var ErrInvalidReviewArgs = errors.New("invalid mark_reviewed arguments")

func (args MarkReviewedArgs) ValidateArgs() error {
	if !events.ValidID(args.EventID) {
		return ErrInvalidReviewArgs
	}
	switch args.ResolutionCode {
	case "investigated", "false_positive", "follow_up":
		return nil
	default:
		return ErrInvalidReviewArgs
	}
}

// DecodeMarkReviewedArgs проверяет аргументы без доступа к хранилищу и инструментам.
func DecodeMarkReviewedArgs(raw []byte) (MarkReviewedArgs, error) {
	var args MarkReviewedArgs
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return args, ErrInvalidReviewArgs
	}
	if err := strictjson.DecodeObject(raw, &args); err != nil {
		return MarkReviewedArgs{}, err
	}
	if err := args.ValidateArgs(); err != nil {
		return MarkReviewedArgs{}, err
	}
	return args, nil
}

func (args MarkReviewedArgs) Digest() ([sha256.Size]byte, error) {
	if err := args.ValidateArgs(); err != nil {
		return [sha256.Size]byte{}, err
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
