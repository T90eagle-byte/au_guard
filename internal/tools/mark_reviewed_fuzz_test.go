package tools_test

import (
	"encoding/json"
	"testing"
	"unicode/utf8"

	"example.org/auguard/internal/tools"
)

func FuzzMarkReviewedArgs(f *testing.F) {
	f.Fuzz(func(t *testing.T, data []byte) {
		args, err := tools.DecodeMarkReviewedArgs(data)
		if err != nil {
			return
		}
		if !utf8.Valid(data) || !json.Valid(data) || args.ValidateArgs() != nil {
			t.Fatal("invalid mark_reviewed arguments accepted")
		}
		switch args.ResolutionCode {
		case "investigated", "false_positive", "follow_up":
		default:
			t.Fatal("resolution outside the approved enum")
		}
	})
}
