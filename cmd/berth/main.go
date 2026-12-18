// Command berth is the plugin platform of luminyra's apps.
//
//	berth -config berth.toml                   serve
//	berth check -config berth.toml             validate the configuration and exit
//	berth admin-key -name backend              make a key for apps[].admin_keys
//	berth admin-key -name ops -operator        make a key for operators
//	berth version                              print the version
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"

	"github.com/luminyra/berth/internal/berth"
	"github.com/luminyra/berth/internal/port/rpc"
	"github.com/luminyra/seal"
	"github.com/luminyra/srv"
)

func main() {
	srv.Main(func(ctx context.Context) error { return run(ctx, os.Args[1:], os.Stdout, nil) })
}

func run(ctx context.Context, args []string, stdout io.Writer, lookup func(string) (string, bool)) error {
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	switch command {
	case "check":
		cfg, err := berth.Load(args[1:], lookup, stdout)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "configuration ok: %d apps, hosted plugins %s\n", len(cfg.Apps), cfg.Hosted.Runtime)
		return err
	case "admin-key":
		return adminKey(args[1:], stdout)
	case "version":
		_, err := fmt.Fprintln(stdout, version())
		return err
	}
	return berth.Run(ctx, args, berth.Options{Version: version(), Lookup: lookup})
}

// adminKey prints a new key, to hand over once, and the record that the
// configuration keeps instead of it.
func adminKey(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("admin-key", flag.ContinueOnError)
	flags.SetOutput(stdout)
	name := flags.String("name", "", "whose key it is, such as the backend's name")
	operator := flags.Bool("operator", false, "make an operator's key, which runs the market, rather than an app backend's")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *name == "" || strings.ContainsAny(*name, "\"\n") {
		return srv.UsageError(errors.New("admin-key: -name is required, without quotes or line breaks"))
	}
	key, record, err := seal.GenerateAPIKey(rpc.KeyPrefix)
	if err != nil {
		return err
	}
	where := "Add the record to the app's admin_keys:\nadmin_keys"
	if *operator {
		where = "Add the record to operators:\noperators"
	}
	_, err = fmt.Fprintf(stdout, `# The key, for its holder alone. berth keeps only its hash.
%s

# %s = [{ name = %q, id = %q, hash = %q }]
`, key, where, *name, record.ID, hex.EncodeToString(record.Hash[:]))
	return err
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "devel"
}
