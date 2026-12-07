package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/secretinput"
)

// printJSON writes v as indented JSON on stdout; nil prints {}.
func printJSON(v any) error {
	if v == nil {
		v = struct{}{}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// emit prints a mutation result: the daemon's JSON body under --json (or
// whenever there is no human line), otherwise the human line. A mutation
// whose answer has no body (204) prints {}.
func emit(c *cli.Context, value any, human string) error {
	if jsonFlag(c) || human == "" {
		return printJSON(value)
	}
	fmt.Fprintln(os.Stdout, human)
	return nil
}

func requireArgs(c *cli.Context, count int, usage string) error {
	if c.NArg() < count {
		return fmt.Errorf("usage: %s", usage)
	}
	return nil
}

// readSecretFor reads the new value from stdin or the terminal prompt.
func readSecretFor(name string, fromStdin bool) (string, error) {
	var val string
	var err error
	if fromStdin {
		val, err = secretinput.Read(os.Stdin)
	} else {
		val, err = readPassword(fmt.Sprintf("Value for %s: ", name))
	}
	if err != nil {
		return "", fmt.Errorf("reading value: %w", err)
	}
	if val == "" {
		return "", fmt.Errorf("value must not be empty")
	}
	return val, nil
}

// argsAndBools splits c's arguments from the named boolean flags given after
// them. urfave/cli v2 stops parsing flags at the first argument, and the
// documented form puts --value-stdin last (`… set <name> --value-stdin`).
// A flag given before the arguments is read as usual.
func argsAndBools(c *cli.Context, names ...string) ([]string, map[string]bool) {
	set := map[string]bool{}
	for _, n := range names {
		set[n] = c.Bool(n)
	}
	args := []string{}
	for _, a := range c.Args().Slice() {
		if n, ok := strings.CutPrefix(a, "--"); ok {
			if _, known := set[n]; known {
				set[n] = true
				continue
			}
		}
		args = append(args, a)
	}
	return args, set
}

// parseArgsAndFlags parses boolean and repeatable string-slice flags whether
// given before or after positional arguments (urfave/cli v2 stops parsing flags
// at the first positional argument). It supports --flag, --flag=value,
// --flag value, and -- to end flag parsing.
func parseArgsAndFlags(c *cli.Context, boolNames, sliceNames []string) (args []string, bools map[string]bool, slicesOut map[string][]string, err error) {
	bools = make(map[string]bool, len(boolNames))
	for _, n := range boolNames {
		bools[n] = c.Bool(n)
	}
	slicesOut = make(map[string][]string, len(sliceNames))
	for _, n := range sliceNames {
		if vals := c.StringSlice(n); len(vals) > 0 {
			cp := make([]string, len(vals))
			copy(cp, vals)
			slicesOut[n] = cp
		}
	}
	raw := c.Args().Slice()
	for i := 0; i < len(raw); i++ {
		a := raw[i]
		if a == "--" {
			args = append(args, raw[i+1:]...)
			break
		}
		if flagBody, ok := strings.CutPrefix(a, "--"); ok {
			name, val, hasEq := strings.Cut(flagBody, "=")
			if _, isBool := bools[name]; isBool {
				if !hasEq {
					bools[name] = true
				} else {
					switch strings.ToLower(val) {
					case "true", "1", "yes":
						bools[name] = true
					case "false", "0", "no":
						bools[name] = false
					default:
						return nil, nil, nil, fmt.Errorf("invalid boolean value %q for --%s", val, name)
					}
				}
				continue
			}
			if _, isSlice := slicesOut[name]; isSlice || sliceContainsName(sliceNames, name) {
				if !hasEq {
					if i+1 >= len(raw) {
						return nil, nil, nil, fmt.Errorf("flag --%s needs a value", name)
					}
					i++
					val = raw[i]
				}
				slicesOut[name] = append(slicesOut[name], val)
				continue
			}
			return nil, nil, nil, fmt.Errorf("unknown flag %s", a)
		}
		args = append(args, a)
	}
	return args, bools, slicesOut, nil
}

func sliceContainsName(names []string, target string) bool {
	for _, n := range names {
		if n == target {
			return true
		}
	}
	return false
}
