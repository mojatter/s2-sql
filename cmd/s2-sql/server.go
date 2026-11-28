package main

import (
	"fmt"
	"os"
	"strings"

	s2sql "github.com/mojatter/s2-sql"
	"github.com/mojatter/s2/server"
)

// defaultExtra is a SQLite file in the working directory.
const defaultExtra = `{"driver":"sqlite","dsn":"s2.db"}`

// serverHelp goes before s2-server's own help, which names s2-server and its defaults.
const serverHelp = `s2-sql server is s2-server with a SQL database as the default storage:
the type defaults to sql, the root to the whole table, and extra to
` + defaultExtra + `, the SQLite file s2.db in the working directory.
In the help below, read "s2-sql server" for "s2-server".

`

// runServer runs s2-server with sql as the default type.
func runServer(args []string) error {
	if helpArg(args) {
		_, _ = fmt.Fprint(os.Stderr, serverHelp)
	}
	applyDefaults(args)
	return server.Run(append([]string{"s2-sql server"}, args...))
}

// applyDefaults makes sql the type, on the whole table of ./s2.db, unless the config file or environment chooses otherwise.
// s2-server's own defaults cannot be changed, so they go in through S2_SERVER_TYPE, server.DefaultRoot and S2_SERVER_EXTRA.
func applyDefaults(args []string) {
	cfg := server.DefaultConfig()
	cfg.Type, cfg.Root = "", ""
	if file := configFileArg(args); file != "" {
		// A file that does not load fails s2-server's own startup with a better message.
		_ = cfg.LoadFile(file)
	}
	if err := cfg.LoadEnv(); err != nil {
		// An environment that does not load fails s2-server's own startup; a default set now would hide it.
		return
	}
	if cfg.Type == "" {
		_ = os.Setenv(server.EnvS2ServerType, string(s2sql.Type))
		cfg.Type = s2sql.Type
	}
	if cfg.Type != s2sql.Type {
		return
	}
	if cfg.Root == "" {
		server.DefaultRoot = ""
	}
	// S2_SERVER_EXTRA replaces the file's extra as a whole, so it is set only when neither has one.
	if len(cfg.Extra) == 0 {
		_ = os.Setenv(server.EnvS2ServerExtra, defaultExtra)
	}
}

// configFileArg returns the -f flag in args, else S2_SERVER_CONFIG.
func configFileArg(args []string) string {
	for i, a := range args {
		if a == "--" {
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || name != "f" {
			continue
		}
		if hasValue {
			return value
		}
		if i+1 < len(args) {
			return args[i+1]
		}
	}
	return os.Getenv(server.EnvS2ServerConfig)
}

// helpArg reports whether args ask for help.
func helpArg(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name, value, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if (name == "h" || name == "help") && value != "false" {
			return true
		}
	}
	return false
}
