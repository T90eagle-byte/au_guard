package httpapi

import (
	"bytes"
	"encoding/json"
	"testing"
	"unicode/utf8"
)

func FuzzEventDecode(f *testing.F) {
	f.Add(bytes.Repeat([]byte{' '}, maxBody+1))
	f.Fuzz(func(t *testing.T, data []byte) {
		event, err := decodeEvent(data, maxBody)
		if err != nil {
			return
		}
		if len(data) > maxBody || !utf8.Valid(data) || !json.Valid(data) {
			t.Fatal("event accepted input outside the JSON or size contract")
		}
		if err := event.Validate(); err != nil {
			t.Fatalf("decoded event is invalid: %v", err)
		}
	})
}
