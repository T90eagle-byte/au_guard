package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"

	"example.org/auguard/internal/buildinfo"
)

type versionInfo struct {
	Version   string `json:"version"`
	Revision  string `json:"revision"`
	GoVersion string `json:"go_version"`
	GOARCH    string `json:"goarch"`
}

func runVersion(args []string, out, errOut io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(errOut, "argument_error: version takes no arguments")
		return 2
	}
	info := versionInfo{
		Version:   buildinfo.Version,
		Revision:  buildinfo.Revision,
		GoVersion: runtime.Version(),
		GOARCH:    runtime.GOARCH,
	}
	if err := json.NewEncoder(out).Encode(info); err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: write_version")
		return 4
	}
	return 0
}
