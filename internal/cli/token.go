package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"example.org/auguard/internal/authn"
)

func runToken(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] != "init" {
		fmt.Fprintln(errOut, "Укажите token init --out-dir DIR")
		return 2
	}
	fs := flag.NewFlagSet("token init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("out-dir", "", "каталог для файлов токенов вне Git")
	err := fs.Parse(args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fs.SetOutput(out)
		fs.Usage()
		return 0
	}
	if err != nil || fs.NArg() != 0 || *dir == "" {
		fmt.Fprintln(errOut, "Укажите token init --out-dir DIR")
		return 2
	}
	path, entries, err := authn.InitTokens(*dir)
	if err != nil {
		fmt.Fprintln(errOut, "Не удалось создать файлы токенов:", err)
		return 4
	}
	fmt.Fprintln(out, path)
	for _, entry := range entries {
		fmt.Fprintln(out, entry.ActorID, entry.Path)
	}
	return 0
}
