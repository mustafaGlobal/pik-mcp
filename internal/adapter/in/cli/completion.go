package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

// CompletionCmd generates shell completion scripts for bash, zsh, fish, or
// PowerShell.
type CompletionCmd struct {
	Shell string `arg:"" enum:"bash,zsh,fish,powershell,pwsh" help:"Target shell: bash, zsh, fish, or powershell (pwsh)."`
}

func (c *CompletionCmd) Run(out io.Writer) error {
	switch c.Shell {
	case "bash":
		_, err := io.WriteString(out, bashCompletionScript)
		return err
	case "zsh":
		_, err := io.WriteString(out, zshCompletionScript)
		return err
	case "fish":
		_, err := io.WriteString(out, fishCompletionScript)
		return err
	case "powershell", "pwsh":
		_, err := io.WriteString(out, powershellCompletionScript)
		return err
	default:
		return fmt.Errorf("unsupported shell %q (use bash, zsh, fish, or powershell)", c.Shell)
	}
}

// CompleteCmd is a hidden passthrough subcommand invoked by shell completion
// scripts (`pik __complete <shell> [prior...] <cur>`).
type CompleteCmd struct {
	Args []string `arg:"" optional:"" help:"Completion tokens: <shell> [prior...] <cur>."`
}

func (c *CompleteCmd) Run(_ context.Context, k *kong.Kong, gateway port.PikGateway, out io.Writer) error {
	if len(c.Args) < 2 {
		return nil
	}
	shell := strings.ToLower(strings.TrimSpace(c.Args[0]))
	tokens := c.Args[1:]
	prior := tokens[:len(tokens)-1]
	cur := tokens[len(tokens)-1]
	if shell == "powershell" {
		// Windows PowerShell 5.1 drops empty native arguments, so the
		// PowerShell script prefixes the current word with a marker.
		cur = strings.TrimPrefix(cur, powershellCurMarker)
	}

	items := completeTokens(k.Model, gateway, prior, cur)
	for _, item := range items {
		switch shell {
		case "zsh", "fish", "powershell":
			if item.Description != "" {
				fmt.Fprintf(out, "%s\t%s\n", item.Value, sanitizeDesc(item.Description))
			} else {
				fmt.Fprintln(out, item.Value)
			}
		default:
			fmt.Fprintln(out, item.Value)
		}
	}
	return nil
}

type completionItem struct {
	Value       string
	Description string
}

func sanitizeDesc(s string) string {
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

func completeTokens(app *kong.Application, gateway port.PikGateway, prior []string, cur string) []completionItem {
	if app == nil || app.Node == nil {
		return nil
	}

	node := app.Node
	var expectFlag *kong.Flag
	positionalIdx := 0

	for _, tok := range prior {
		if expectFlag != nil {
			expectFlag = nil
			continue
		}
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "--") {
			if strings.Contains(tok, "=") {
				continue
			}
			if f := lookupLongFlag(node, tok[2:]); f != nil && !f.IsBool() {
				expectFlag = f
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			if len(tok) == 2 {
				if f := lookupShortFlag(node, rune(tok[1])); f != nil && !f.IsBool() {
					expectFlag = f
				}
			}
			continue
		}
		if child := lookupChildCommand(node, tok); child != nil {
			node = child
			positionalIdx = 0
		} else {
			positionalIdx++
		}
	}

	// 1. Completing the value of a flag from the previous token.
	if expectFlag != nil {
		return flagValueCompletions(node, expectFlag, gateway, cur)
	}

	// 2. Completing `--flag=value`.
	if strings.HasPrefix(cur, "--") {
		if eq := strings.IndexByte(cur, '='); eq > 2 {
			flagName := cur[2:eq]
			valPrefix := cur[eq+1:]
			if f := lookupLongFlag(node, flagName); f != nil && !f.IsBool() {
				vals := flagValueCompletions(node, f, gateway, valPrefix)
				for i := range vals {
					vals[i].Value = "--" + flagName + "=" + vals[i].Value
				}
				return vals
			}
			return nil
		}
	}

	// 3. Completing a flag name (`-` or `--`).
	if strings.HasPrefix(cur, "-") {
		return flagNameCompletions(node, cur)
	}

	// 4. Completing a subcommand or positional argument.
	var items []completionItem
	for _, child := range node.Children {
		if child.Hidden || child.Type != kong.CommandNode || child.Name == "__complete" {
			continue
		}
		if strings.HasPrefix(child.Name, cur) {
			items = append(items, completionItem{
				Value:       child.Name,
				Description: child.Help,
			})
		}
	}

	// Enum values on the active positional argument (e.g. `pik completion bash|zsh|fish|powershell`).
	if positionalIdx < len(node.Positional) {
		pos := node.Positional[positionalIdx]
		if pos.Enum != "" {
			for _, v := range strings.Split(pos.Enum, ",") {
				v = strings.TrimSpace(v)
				if v != "" && strings.HasPrefix(v, cur) {
					items = append(items, completionItem{Value: v})
				}
			}
		}
	}

	// Dynamic watch name completions for `pik watch run <name>`, `pik watch rm <name>`, and `pik watch history <name>`.
	cmdPath := commandPath(node)
	if (cmdPath == "watch run" || cmdPath == "watch rm" || cmdPath == "watch history") && positionalIdx == 0 {
		items = append(items, watchNameCompletions(cur)...)
	}

	sortCompletionItems(items)
	return items
}

func commandPath(node *kong.Node) string {
	var parts []string
	for cur := node; cur != nil && cur.Type == kong.CommandNode; cur = cur.Parent {
		parts = append(parts, cur.Name)
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, " ")
}

func lookupChildCommand(node *kong.Node, name string) *kong.Node {
	for _, child := range node.Children {
		if child.Hidden || child.Type != kong.CommandNode || child.Name == "__complete" {
			continue
		}
		if child.Name == name {
			return child
		}
		for _, alias := range child.Aliases {
			if alias == name {
				return child
			}
		}
	}
	return nil
}

func lookupLongFlag(node *kong.Node, name string) *kong.Flag {
	for _, group := range node.AllFlags(false) {
		for _, f := range group {
			if f.Hidden {
				continue
			}
			if f.Name == name {
				return f
			}
			for _, alias := range f.Aliases {
				if alias == name {
					return f
				}
			}
		}
	}
	return nil
}

func lookupShortFlag(node *kong.Node, short rune) *kong.Flag {
	for _, group := range node.AllFlags(false) {
		for _, f := range group {
			if f.Hidden {
				continue
			}
			if f.Short == short {
				return f
			}
		}
	}
	return nil
}

func flagNameCompletions(node *kong.Node, cur string) []completionItem {
	seen := map[string]bool{}
	var items []completionItem
	for _, group := range node.AllFlags(false) {
		for _, f := range group {
			if f.Hidden {
				continue
			}
			long := "--" + f.Name
			if !seen[long] && strings.HasPrefix(long, cur) {
				seen[long] = true
				items = append(items, completionItem{
					Value:       long,
					Description: f.Help,
				})
			}
			if f.Tag != nil && f.Tag.Negatable != "" {
				neg := "--no-" + f.Name
				if f.Tag.Negatable != "_" {
					neg = "--" + f.Tag.Negatable
				}
				if !seen[neg] && strings.HasPrefix(neg, cur) {
					seen[neg] = true
					items = append(items, completionItem{
						Value:       neg,
						Description: "Negate --" + f.Name,
					})
				}
			}
			if cur == "-" && f.Short != 0 {
				short := "-" + string(f.Short)
				if !seen[short] {
					seen[short] = true
					items = append(items, completionItem{
						Value:       short,
						Description: f.Help,
					})
				}
			}
		}
	}
	sortCompletionItems(items)
	return items
}

func flagValueCompletions(node *kong.Node, f *kong.Flag, gateway port.PikGateway, prefix string) []completionItem {
	var raw []completionItem
	if f.Enum != "" {
		for _, v := range strings.Split(f.Enum, ",") {
			v = strings.TrimSpace(v)
			if v != "" {
				raw = append(raw, completionItem{Value: v})
			}
		}
	} else {
		path := commandPath(node)
		switch f.Name {
		case "state":
			if strings.Contains(path, "my-listings") {
				raw = valuesToItems("active", "finished", "inactive", "expired", "hidden")
			} else {
				raw = valuesToItems("new", "used")
			}
		case "sort-by":
			raw = []completionItem{
				{Value: "price", Description: "Sort by price in KM"},
				{Value: "created", Description: "Sort by creation date"},
				{Value: "renewed", Description: "Sort by last bumped date"},
				{Value: "year", Description: "Sort by vehicle year"},
				{Value: "km", Description: "Sort by mileage"},
				{Value: "distance", Description: "Sort by distance from --near"},
				{Value: "discount", Description: "Sort by discount percentage"},
				{Value: "price_per_m2", Description: "Sort by price per square meter"},
			}
		case "sort-order":
			raw = valuesToItems("asc", "desc")
		case "format":
			raw = []completionItem{
				{Value: "txt", Description: "Human-readable table/text"},
				{Value: "json", Description: "Schema-v1 JSON document"},
				{Value: "jsonl", Description: "Newline-delimited JSON"},
				{Value: "csv", Description: "RFC 4180 CSV"},
				{Value: "tsv", Description: "Tab-separated values"},
			}
		case "currency":
			raw = valuesToItems("KM", "EUR")
		case "listing-type":
			raw = valuesToItems("sell", "buy", "rent")
		case "fuel":
			raw = valuesToItems("benzin", "dizel", "plin", "hibrid", "elektro")
		case "transmission":
			raw = valuesToItems("manual", "automatic")
		case "seller-type":
			raw = valuesToItems("shop", "private")
		case "per-unit":
			raw = valuesToItems("auto", "price", "m2")
		case "webhook-format":
			raw = valuesToItems("auto", "json", "ntfy", "discord", "telegram")
		case "profile":
			raw = profileCompletions(gateway)
		case "days":
			if strings.Contains(path, "discount") {
				raw = valuesToItems("3", "7", "30")
			} else if strings.Contains(path, "sponsor") {
				raw = valuesToItems("1", "2", "3", "5", "7", "14", "21", "30")
			}
		case "refresh-every":
			raw = valuesToItems("0", "3", "6", "8", "24")
		case "min-age":
			raw = valuesToItems("6h", "12h", "24h", "48h", "7d")
		case "window":
			raw = valuesToItems("08:00-21:00", "09:00-20:00", "07:00-22:00")
		case "interval":
			if strings.HasPrefix(path, "watch") {
				raw = valuesToItems("5m", "10m", "15m", "30m", "1h", "2h")
			} else {
				raw = valuesToItems("1h", "2h", "4h", "6h", "12h", "24h")
			}
		case "percent":
			if strings.Contains(path, "discount") {
				raw = valuesToItems("5", "10", "15", "20", "25", "30")
			}
		case "type":
			if strings.Contains(path, "sponsor") {
				raw = valuesToItems("0", "1", "2")
			}
		}
	}

	var out []completionItem
	for _, item := range raw {
		if strings.HasPrefix(item.Value, prefix) {
			out = append(out, item)
		}
	}
	return out
}

func valuesToItems(vals ...string) []completionItem {
	items := make([]completionItem, 0, len(vals))
	for _, v := range vals {
		items = append(items, completionItem{Value: v})
	}
	return items
}

func profileCompletions(gateway port.PikGateway) []completionItem {
	seen := map[string]bool{}
	var items []completionItem
	if pg, ok := port.AsProfileGateway(gateway); ok {
		if profiles, err := pg.ListProfiles(); err == nil {
			for _, p := range profiles {
				seen[p.Name] = true
				desc := "Saved auth profile"
				if p.Username != "" {
					desc = "@" + p.Username
				}
				items = append(items, completionItem{Value: p.Name, Description: desc})
			}
		}
	}
	if !seen["default"] {
		items = append(items, completionItem{Value: "default", Description: "Default auth.json profile"})
	}
	sortCompletionItems(items)
	return items
}

func watchNameCompletions(prefix string) []completionItem {
	store, err := service.DefaultWatchStore()
	if err != nil {
		return nil
	}
	list, err := store.List()
	if err != nil {
		return nil
	}
	var items []completionItem
	for _, w := range list {
		if strings.HasPrefix(w.Name, prefix) {
			desc := w.Search
			if desc == "" && w.Query != nil {
				desc = w.Query.DisplayString()
			}
			items = append(items, completionItem{
				Value:       w.Name,
				Description: desc,
			})
		}
	}
	return items
}

func sortCompletionItems(items []completionItem) {
	sort.Slice(items, func(i, j int) bool {
		return items[i].Value < items[j].Value
	})
}

const bashCompletionScript = `# bash completion for pik                                  -*- shell-script -*-

_pik_completions() {
    local cur
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    local -a words
    if (( COMP_CWORD > 1 )); then
        words=("${COMP_WORDS[@]:1:COMP_CWORD-1}")
    else
        words=()
    fi
    local out
    out="$(pik __complete bash "${words[@]}" "$cur" 2>/dev/null)" || return 0
    local -a candidates=()
    local line
    while IFS= read -r line; do
        [[ -n "$line" ]] && candidates+=("$line")
    done <<< "$out"
    if (( ${#candidates[@]} > 0 )); then
        COMPREPLY=($(compgen -W "${candidates[*]}" -- "$cur"))
    fi
}

complete -o default -F _pik_completions pik
`

const zshCompletionScript = `#compdef pik

_pik() {
    local -a entries
    local cur="${words[CURRENT]}"
    local -a prev_words
    if (( CURRENT > 2 )); then
        prev_words=("${words[2,CURRENT-1]}")
    else
        prev_words=()
    fi
    local val desc
    while IFS=$'\t' read -r val desc; do
        [[ -z "$val" ]] && continue
        val="${val//:/\\:}"
        if [[ -n "$desc" ]]; then
            entries+=("${val}:${desc}")
        else
            entries+=("${val}")
        fi
    done < <(pik __complete zsh "${prev_words[@]}" "$cur" 2>/dev/null)
    if (( ${#entries[@]} > 0 )); then
        _describe -t pik 'pik' entries
    else
        _files
    fi
}

compdef _pik pik
`

const fishCompletionScript = `# fish completion for pik

function __pik_complete
    set -l tokens (commandline -opc)
    set -e tokens[1]
    set -l cur (commandline -ct)
    pik __complete fish $tokens $cur 2>/dev/null
end

complete -c pik -f -a '(__pik_complete)'
`

// powershellCurMarker prefixes the word being completed in the PowerShell
// script so an empty word survives Windows PowerShell 5.1's native argument
// passing.
const powershellCurMarker = "cur:"

const powershellCompletionScript = `# PowerShell completion for pik
# Load it in the current session:
#     pik completion powershell | Out-String | Invoke-Expression
# Or add that line to $PROFILE to load it in every session.

Register-ArgumentCompleter -Native -CommandName 'pik', 'pik.exe' -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)

    $prior = @()
    $elements = @($commandAst.CommandElements)
    for ($i = 1; $i -lt $elements.Count; $i++) {
        $element = $elements[$i]
        if ($element.Extent.EndOffset -gt $cursorPosition) { break }
        if ($wordToComplete -ne '' -and $element.Extent.EndOffset -eq $cursorPosition) { break }
        if ($element -is [System.Management.Automation.Language.StringConstantExpressionAst]) {
            $prior += $element.Value
        } else {
            $prior += $element.Extent.Text
        }
    }

    $lines = & pik __complete powershell @prior ('cur:' + $wordToComplete) 2>$null
    foreach ($line in @($lines)) {
        if ([string]::IsNullOrEmpty($line)) { continue }
        $parts = $line -split "` + "`" + `t", 2
        $value = $parts[0]
        $tooltip = $value
        if ($parts.Count -gt 1 -and $parts[1]) { $tooltip = $parts[1] }
        if ($value.StartsWith($wordToComplete, [System.StringComparison]::OrdinalIgnoreCase)) {
            $text = $value
            if ($value -match '[\s''"$` + "`" + `@#;,(){}|&<>]') { $text = "'" + ($value -replace "'", "''") + "'" }
            [System.Management.Automation.CompletionResult]::new($text, $value, 'ParameterValue', $tooltip)
        }
    }
}
`
