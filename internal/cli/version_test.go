package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"example.org/auguard/internal/buildinfo"
)

type versionErrorWriter struct{}

func (versionErrorWriter) Write([]byte) (int, error) {
	return 0, errors.New("fixture write failure")
}

func TestVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := Run(ctx, []string{"version"}, nil, &out, &errOut); code != 0 || errOut.Len() != 0 {
		t.Fatalf("version exit=%d, stderr=%q", code, errOut.String())
	}
	var info versionInfo
	d := json.NewDecoder(&out)
	if err := d.Decode(&info); err != nil {
		t.Fatal(err)
	}
	if d.Decode(new(any)) != io.EOF {
		t.Fatal("version must emit exactly one JSON object")
	}
	if info.Version != buildinfo.Version || info.Revision != buildinfo.Revision || info.GoVersion != runtime.Version() {
		t.Fatalf("unexpected build info: %+v", info)
	}
}

func TestVersionOutputFailure(t *testing.T) {
	var errOut bytes.Buffer
	code := Run(context.Background(), []string{"version"}, nil, versionErrorWriter{}, &errOut)
	if code != 4 || !strings.Contains(errOut.String(), "infrastructure_error: write_version") {
		t.Fatalf("exit=%d, stderr=%q", code, errOut.String())
	}
}

func TestVersionArchitecture(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"version"}, nil, &out, &errOut); code != 0 {
		t.Fatalf("version exit=%d, stderr=%q", code, errOut.String())
	}
	var fields map[string]string
	if err := json.Unmarshal(out.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if got := fields["goarch"]; got != runtime.GOARCH {
		t.Fatalf("goarch=%q, want %q", got, runtime.GOARCH)
	}
}
