package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/AbrahamCete/reec-cli/internal/reec"
)

// App wires dependencies for CLI command execution.
type App struct {
	Version string
	Client  *reec.Client
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	RunMCP  func(ctx context.Context, client *reec.Client, stdin io.Reader, stdout io.Writer) error
}

// Run executes the CLI command and returns a stable exit code (0/1/2/3).
func (a *App) Run(ctx context.Context, args []string) int {
	if a.Client == nil {
		a.Client = reec.NewClient()
	}
	if a.Version == "" {
		a.Version = "dev"
	}

	if len(args) == 0 {
		if err := writeContext(ctx, a.Stdout, []byte(rootUsage())); err != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}

	for _, arg := range args {
		if reec.HasControlChars(arg) {
			return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), &reec.ValidationError{Message: "arguments must not contain control or formatting characters"})
		}
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "-h", "--help":
		if len(rest) > 0 {
			return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), &reec.ValidationError{Message: "unexpected arguments after --help; use 'reec help [command]'"})
		}
		if err := writeContext(ctx, a.Stdout, []byte(rootUsage())); err != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK

	case "help":
		return a.runHelp(ctx, rest)

	case "version", "--version":
		return a.runVersion(ctx, rest)

	case "count":
		return a.runCount(ctx, rest)

	case "search":
		return a.runSearch(ctx, rest)

	case "study":
		return a.runStudy(ctx, rest)

	case "filters":
		return a.runFilters(ctx, rest)

	case "mcp":
		return a.runMCP(ctx, rest)

	default:
		return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), &reec.ValidationError{
			Message: fmt.Sprintf("unknown command %q; run 'reec help' for usage", sanitizeText(cmd)),
		})
	}
}

type flagSpec struct {
	isBool bool
}

type parsedFlags struct {
	values     map[string]string
	boolValues map[string]bool
	seen       map[string]bool
	positional []string
	wantHelp   bool
}

func parseStrictFlags(args []string, specs map[string]flagSpec) (*parsedFlags, error) {
	pf := &parsedFlags{
		values:     make(map[string]string),
		boolValues: make(map[string]bool),
		seen:       make(map[string]bool),
	}
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOfFlags && a == "--" {
			endOfFlags = true
			continue
		}
		if endOfFlags || !strings.HasPrefix(a, "-") || a == "-" {
			pf.positional = append(pf.positional, a)
			continue
		}
		if a == "-h" || a == "--help" {
			pf.wantHelp = true
			continue
		}
		if !strings.HasPrefix(a, "--") {
			return nil, &reec.ValidationError{Message: fmt.Sprintf("unknown flag %q", sanitizeText(a))}
		}

		name := a[2:]
		var val string
		hasEq := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			val = name[eq+1:]
			name = name[:eq]
			hasEq = true
		}

		spec, ok := specs[name]
		if !ok {
			return nil, &reec.ValidationError{Message: fmt.Sprintf("unknown flag --%s", sanitizeText(name))}
		}
		if pf.seen[name] {
			return nil, &reec.ValidationError{Message: fmt.Sprintf("flag --%s must not be repeated", name)}
		}
		pf.seen[name] = true

		if spec.isBool {
			if !hasEq {
				pf.boolValues[name] = true
				continue
			}
			b, err := strconv.ParseBool(val)
			if err != nil {
				return nil, &reec.ValidationError{Message: fmt.Sprintf("flag --%s expects a boolean value (true or false)", name)}
			}
			pf.boolValues[name] = b
			continue
		}

		if !hasEq {
			if i+1 >= len(args) {
				return nil, &reec.ValidationError{Message: fmt.Sprintf("flag --%s requires a value", name)}
			}
			i++
			val = args[i]
		}
		if strings.TrimSpace(val) == "" {
			return nil, &reec.ValidationError{Message: fmt.Sprintf("flag --%s must not be empty", name)}
		}
		pf.values[name] = val
	}
	return pf, nil
}

func (a *App) runHelp(ctx context.Context, args []string) int {
	if len(args) == 0 {
		if err := writeContext(ctx, a.Stdout, []byte(rootUsage())); err != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if len(args) > 1 {
		return WriteError(ctx, a.Stderr, false, &reec.ValidationError{Message: "help accepts at most one command name"})
	}
	text, ok := commandUsage(args[0])
	if !ok {
		return WriteError(ctx, a.Stderr, false, &reec.ValidationError{Message: fmt.Sprintf("unknown help topic %q", sanitizeText(args[0]))})
	}
	if err := writeContext(ctx, a.Stdout, []byte(text)); err != nil {
		return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runVersion(ctx context.Context, args []string) int {
	pf, err := parseStrictFlags(args, map[string]flagSpec{
		"human": {isBool: true},
	})
	if err != nil {
		return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), err)
	}
	if pf.wantHelp {
		text, _ := commandUsage("version")
		if werr := writeContext(ctx, a.Stdout, []byte(text)); werr != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if len(pf.positional) > 0 {
		return WriteError(ctx, a.Stderr, pf.boolValues["human"], &reec.ValidationError{Message: "version accepts no positional arguments"})
	}
	if pf.boolValues["human"] {
		if werr := writeContext(ctx, a.Stdout, []byte(fmt.Sprintf("reec %s\n", sanitizeText(a.Version)))); werr != nil {
			return WriteError(ctx, a.Stderr, true, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	payload := map[string]string{
		"name":    "reec",
		"version": a.Version,
	}
	if werr := writeJSON(ctx, a.Stdout, payload); werr != nil {
		return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
	}
	return ExitOK
}

func parseLimitOffsetFlags(pf *parsedFlags) (int, int, error) {
	limit := reec.DefaultLimit
	if pf.seen["limit"] {
		v, err := reec.ParseStrictBase10Int(pf.values["limit"])
		if err != nil {
			return 0, 0, &reec.ValidationError{Message: "flag --limit must be a non-negative integer"}
		}
		limit = v
	}
	offset := 0
	if pf.seen["offset"] {
		v, err := reec.ParseStrictBase10Int(pf.values["offset"])
		if err != nil {
			return 0, 0, &reec.ValidationError{Message: "flag --offset must be a non-negative integer"}
		}
		offset = v
	}
	if err := reec.ValidateLimitOffset(limit, offset); err != nil {
		return 0, 0, err
	}
	return limit, offset, nil
}

func (a *App) runCount(ctx context.Context, args []string) int {
	pf, err := parseStrictFlags(args, map[string]flagSpec{
		"human": {isBool: true},
	})
	if err != nil {
		return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), err)
	}
	if pf.wantHelp {
		text, _ := commandUsage("count")
		if werr := writeContext(ctx, a.Stdout, []byte(text)); werr != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	human := pf.boolValues["human"]
	if len(pf.positional) > 0 {
		return WriteError(ctx, a.Stderr, human, &reec.ValidationError{Message: "count accepts no positional arguments"})
	}
	res, err := a.Client.Count(ctx)
	if err != nil {
		return WriteError(ctx, a.Stderr, human, err)
	}
	if human {
		if werr := renderCountHuman(ctx, a.Stdout, res); werr != nil {
			return WriteError(ctx, a.Stderr, true, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if werr := writeJSON(ctx, a.Stdout, res); werr != nil {
		return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
	}
	return ExitOK
}

func (a *App) runSearch(ctx context.Context, args []string) int {
	pf, err := parseStrictFlags(args, map[string]flagSpec{
		"limit":         {},
		"offset":        {},
		"correct-query": {isBool: true},
		"human":         {isBool: true},
	})
	if err != nil {
		return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), err)
	}
	if pf.wantHelp {
		text, _ := commandUsage("search")
		if werr := writeContext(ctx, a.Stdout, []byte(text)); werr != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	human := pf.boolValues["human"]
	if len(pf.positional) != 1 {
		return WriteError(ctx, a.Stderr, human, &reec.ValidationError{Message: "search requires exactly one positional argument: <query>"})
	}
	limit, offset, err := parseLimitOffsetFlags(pf)
	if err != nil {
		return WriteError(ctx, a.Stderr, human, err)
	}
	res, err := a.Client.SearchWithOptions(ctx, pf.positional[0], reec.SearchOptions{
		Limit:        limit,
		Offset:       offset,
		CorrectQuery: pf.boolValues["correct-query"],
	})
	if err != nil {
		return WriteError(ctx, a.Stderr, human, err)
	}
	if human {
		if werr := renderSearchHuman(ctx, a.Stdout, res); werr != nil {
			return WriteError(ctx, a.Stderr, true, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if werr := writeJSON(ctx, a.Stdout, res); werr != nil {
		return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
	}
	return ExitOK
}

func (a *App) runStudy(ctx context.Context, args []string) int {
	pf, err := parseStrictFlags(args, map[string]flagSpec{
		"human": {isBool: true},
	})
	if err != nil {
		return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), err)
	}
	if pf.wantHelp {
		text, _ := commandUsage("study")
		if werr := writeContext(ctx, a.Stdout, []byte(text)); werr != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	human := pf.boolValues["human"]
	if len(pf.positional) != 1 {
		return WriteError(ctx, a.Stderr, human, &reec.ValidationError{Message: "study requires exactly one positional argument: <euct>"})
	}
	res, err := a.Client.GetStudy(ctx, pf.positional[0])
	if err != nil {
		return WriteError(ctx, a.Stderr, human, err)
	}
	if human {
		if werr := renderStudyHuman(ctx, a.Stdout, res); werr != nil {
			return WriteError(ctx, a.Stderr, true, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if werr := writeJSON(ctx, a.Stdout, res); werr != nil {
		return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
	}
	return ExitOK
}

func (a *App) runFilters(ctx context.Context, args []string) int {
	pf, err := parseStrictFlags(args, map[string]flagSpec{
		"catalog": {},
		"human":   {isBool: true},
	})
	if err != nil {
		return WriteError(ctx, a.Stderr, EffectiveHumanFlag(args), err)
	}
	if pf.wantHelp {
		text, _ := commandUsage("filters")
		if werr := writeContext(ctx, a.Stdout, []byte(text)); werr != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	human := pf.boolValues["human"]
	if len(pf.positional) > 0 {
		return WriteError(ctx, a.Stderr, human, &reec.ValidationError{Message: "filters accepts no positional arguments"})
	}
	res, err := a.Client.FilterCatalog(ctx, pf.values["catalog"])
	if err != nil {
		return WriteError(ctx, a.Stderr, human, err)
	}
	if human {
		if werr := renderFiltersHuman(ctx, a.Stdout, res); werr != nil {
			return WriteError(ctx, a.Stderr, true, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if werr := writeJSON(ctx, a.Stdout, res); werr != nil {
		return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
	}
	return ExitOK
}

func (a *App) runMCP(ctx context.Context, args []string) int {
	pf, err := parseStrictFlags(args, map[string]flagSpec{})
	if err != nil {
		return WriteError(ctx, a.Stderr, false, err)
	}
	if pf.wantHelp {
		text, _ := commandUsage("mcp")
		if werr := writeContext(ctx, a.Stdout, []byte(text)); werr != nil {
			return WriteError(ctx, a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if len(pf.positional) > 0 {
		return WriteError(ctx, a.Stderr, false, &reec.ValidationError{Message: "mcp accepts no positional arguments"})
	}
	if a.RunMCP == nil {
		return WriteError(ctx, a.Stderr, false, fmt.Errorf("MCP server runner is not configured"))
	}
	if err := a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout); err != nil {
		return WriteError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func rootUsage() string {
	return `reec - Read-only CLI and MCP server for Spain's official REec clinical trials registry (AEMPS)

Usage:
  reec <command> [flags]

Commands:
  count              Count clinical trials registered in REec
  search <query>     Search ARISE clinical trials with local pagination (--limit, --offset,
                     --correct-query)
  study <euct>       Fetch full details for one study by EUCT / EudraCT identifier
  filters            List official REec filter catalogs, all or one with --catalog
  mcp                Run the hardened read-only MCP server over stdio
  version            Print version information (JSON by default, --human for text)
  help [command]     Show help for a command

Environment:
  REEC_BASE_URL      Loopback-only base URL override for local testing (localhost, 127.0.0.1, ::1)

Exit codes:
  0  Success
  1  Upstream, network, response-shape, or output error
  2  Validation, flag, or configuration error
  3  Not found

Data source: AEMPS REec (https://reec.aemps.es/reec/public/web.html)
Legal notice: https://www.aemps.gob.es/aviso-legal/
`
}

func commandUsage(cmd string) (string, bool) {
	switch cmd {
	case "count":
		return `Usage: reec count [--human]

Count the clinical trials currently registered in Spain's REec registry.

Flags:
  --human                     Format output as sanitized human-readable text
`, true
	case "search":
		return `Usage: reec search [--limit N] [--offset N] [--correct-query] [--human] [--] <query>

Search REec clinical trials through the ARISE full-text endpoint and paginate
the returned results locally. Reports total_results, returned, and has_more.

By default the query is searched exactly as written, including accents, spelling,
and language. English terms usually match far more trials; a Spanish phrase can
miss nearly all of them: "cáncer de mama" returns about 8 trials and
"breast cancer" about 830. With --correct-query, REec may repair or translate the
query first (slower); the output then reports correct_query, query_corrected, and
executed_query.

Flags:
  --limit <N>                 Results per page (1..200, default 25)
  --offset <N>                Pagination offset (default 0)
  --correct-query             Let REec repair or translate the query (default false)
  --human                     Format output as sanitized human-readable text
`, true
	case "study":
		return `Usage: reec study [--human] [--] <euct>

Fetch full details for one study by EUCT / EudraCT identifier
(for example, 2023-508832-68-00). Uses an ephemeral per-call session cookie.

Dates are Europe/Madrid calendar dates (YYYY-MM-DD). Each site has a status:
inactive (authorized, recruitment not started), active, or closed.

Flags:
  --human                     Format output as sanitized human-readable text
`, true
	case "filters":
		return `Usage: reec filters [--catalog NAME] [--human]

List the official REec filter catalogs: CCAA, therapeutic areas, ATC codes,
and hospitals (about 15,000 entries).

Flags:
  --catalog <name>            Fetch one catalog only: ccaa, areas_terapeuticas,
                              codigos_atc, or hospitales (default: all four)
  --human                     Format output as sanitized human-readable text
`, true
	case "mcp":
		return `Usage: reec mcp

Start the strictly read-only MCP JSON-RPC 2.0 server over stdin/stdout.
Exposes 4 read-only tools: reec_count, reec_search_trials, reec_get_study,
and reec_list_filters.
`, true
	case "version":
		return `Usage: reec version [--human]

Print CLI version information (JSON by default, plain text with --human).
`, true
	case "help":
		return rootUsage(), true
	default:
		return "", false
	}
}
