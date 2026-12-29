// Command check-routing validates an API settings file, and shows how its routing differs from another version of it.
//
// The file is accepted or rejected by [config.ParseAPISettings], which applications should also load it with. Settings
// that are valid, but probably wrong, give warnings. It only reads files: it cannot tell if a Slack channel exists.
//
// The exit code is 0 if the file is valid, 1 if it is not (with -strict, also if there are warnings), and 2 if the
// command is used incorrectly or a file cannot be read. Note that "go run" turns every exit code but 0 into 1.
// Differences do not affect the exit code.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/types"
)

const (
	exitValid   = 0
	exitInvalid = 1
	exitError   = 2

	defaultMaxKeys = 20
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	path, oldPath, keysPath string
	maxKeys                 int
	strict                  bool
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return exitValid
	}

	if err != nil {
		return exitError
	}

	valid, err := check(opts, stdout)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitError
	}

	if !valid {
		return exitInvalid
	}

	return exitValid
}

func parseOptions(args []string, stderr io.Writer) (*options, error) {
	opts := &options{}

	flags := flag.NewFlagSet("check-routing", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: check-routing [flags] <settings file>")
		flags.PrintDefaults()
	}

	flags.StringVar(&opts.oldPath, "old", "", "previous version of the settings file, to show what is routed differently")
	flags.StringVar(&opts.keysPath, "keys", "", "file with additional route keys to compare, one per line")
	flags.IntVar(&opts.maxKeys, "max", defaultMaxKeys, "maximum number of route keys to print for each difference (0 is no limit)")
	flags.BoolVar(&opts.strict, "strict", false, "fail if there are warnings")

	if err := flags.Parse(args); err != nil {
		return nil, err
	}

	if flags.NArg() != 1 {
		flags.Usage()
		return nil, errors.New("expected one settings file")
	}

	opts.path = flags.Arg(0)

	return opts, nil
}

// check prints the result, and returns false if the settings file should be rejected.
func check(opts *options, stdout io.Writer) (bool, error) {
	// Read all files first, so that a wrong path is never mistaken for a result.
	data, err := os.ReadFile(opts.path) // #nosec G304 G703 -- the user of the command chooses the file
	if err != nil {
		return false, err
	}

	var oldData []byte
	if opts.oldPath != "" {
		if oldData, err = os.ReadFile(opts.oldPath); err != nil { // #nosec G304 G703 -- the user of the command chooses the file
			return false, err
		}
	}

	extraKeys, err := readKeys(opts.keysPath)
	if err != nil {
		return false, err
	}

	settings, err := config.ParseAPISettings(data, &types.NoopLogger{})
	if err != nil {
		fmt.Fprintf(stdout, "INVALID: %s\n%s\n", opts.path, err)
		return false, nil
	}

	warnings := settings.Warnings()
	for _, warning := range warnings {
		fmt.Fprintf(stdout, "WARNING: %s\n", warning)
	}

	valid := !opts.strict || len(warnings) == 0

	if valid {
		fmt.Fprintf(stdout, "VALID: %s (%d routes, %d routing rules, %d warnings)\n",
			opts.path, len(settings.Routes), len(settings.RoutingRules), len(warnings))
	} else {
		fmt.Fprintf(stdout, "INVALID: %s has warnings, which are not allowed with -strict\n", opts.path)
	}

	if opts.oldPath == "" {
		return valid, nil
	}

	oldSettings, err := config.ParseAPISettings(oldData, &types.NoopLogger{})
	if err != nil {
		// Not a failure: the new file may be the fix.
		fmt.Fprintf(stdout, "\nCannot compare the routing, since the old file is invalid: %s\n%s\n", opts.oldPath, err)
		return valid, nil
	}

	fmt.Fprintln(stdout)
	compareSettings(oldSettings, settings, extraKeys, opts.maxKeys, stdout)

	return valid, nil
}
