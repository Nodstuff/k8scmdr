package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var updateDocs = flag.Bool("update", false, "rewrite docs/commands.md")

const commandsDoc = "../../docs/commands.md"

// TestCommandsDoc keeps docs/commands.md the same as the CLI's own help.
// After changing a command, run `make docs`.
func TestCommandsDoc(t *testing.T) {
	got := commandReference(newRoot())
	if *updateDocs {
		if err := os.WriteFile(commandsDoc, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(commandsDoc)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Fatal("docs/commands.md is stale; run `make docs`")
	}
}

// TestEveryCommandIsExplained: each command says more than its one-line
// summary, and shows how to use it.
func TestEveryCommandIsExplained(t *testing.T) {
	for _, c := range commands(newRoot()) {
		if c.Long == "" {
			t.Errorf("%s has no Long help", c.CommandPath())
		}
		if c.Runnable() && c.HasParent() && c.Example == "" {
			t.Errorf("%s has no Example", c.CommandPath())
		}
	}
}

// commands lists root's commands depth first, without help and completion.
func commands(root *cobra.Command) []*cobra.Command {
	out := []*cobra.Command{root}
	for _, c := range root.Commands() {
		if !c.IsAvailableCommand() || c.Name() == "help" || c.Name() == "completion" {
			continue
		}
		out = append(out, commands(c)...)
	}
	return out
}

func commandReference(root *cobra.Command) string {
	var b bytes.Buffer
	b.WriteString("# Command reference\n\n")
	b.WriteString("<!-- Generated from the CLI's help by `make docs`. Do not edit. -->\n\n")
	b.WriteString("Every command, as `k8scmdr <command> --help` prints it. For how the\n")
	b.WriteString("pieces fit together, start with the [README](../README.md).\n\n")
	all := commands(root)
	for _, c := range all {
		depth := strings.Count(c.CommandPath(), " ")
		fmt.Fprintf(&b, "%s- [`%s`](#%s) — %s\n", strings.Repeat("  ", max(depth-1, 0)), c.CommandPath(), anchor(c), c.Short)
	}
	for _, c := range all {
		fmt.Fprintf(&b, "\n## %s\n\n", c.CommandPath())
		long := c.Long
		if long == "" {
			long = c.Short
		}
		b.WriteString(escapeProse(strings.TrimSpace(long)) + "\n")
		if c.Runnable() {
			fmt.Fprintf(&b, "\n```text\n%s\n```\n", c.UseLine())
		}
		if c.Example != "" {
			fmt.Fprintf(&b, "\nExamples:\n\n```sh\n%s\n```\n", dedent(c.Example))
		}
		flags := visibleFlags(c)
		if len(flags) > 0 {
			b.WriteString("\n| Flag | Default | |\n|---|---|---|\n")
			for _, f := range flags {
				name := "`--" + f.Name + "`"
				if f.Shorthand != "" {
					name = "`-" + f.Shorthand + "`, " + name
				}
				def := ""
				if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "[]" && f.DefValue != "0" && f.DefValue != "0s" {
					def = "`" + f.DefValue + "`"
				}
				fmt.Fprintf(&b, "| %s | %s | %s |\n", name, def, escapeProse(strings.ReplaceAll(f.Usage, "|", `\|`)))
			}
		}
		if subs := available(c); len(subs) > 0 {
			b.WriteString("\nCommands:\n\n")
			for _, s := range subs {
				fmt.Fprintf(&b, "- [`%s`](#%s) — %s\n", s.CommandPath(), anchor(s), s.Short)
			}
		}
	}
	return b.String()
}

func available(c *cobra.Command) []*cobra.Command {
	var out []*cobra.Command
	for _, s := range c.Commands() {
		if s.IsAvailableCommand() && s.Name() != "help" && s.Name() != "completion" {
			out = append(out, s)
		}
	}
	return out
}

func visibleFlags(c *cobra.Command) []*pflag.Flag {
	var out []*pflag.Flag
	add := func(f *pflag.Flag) {
		if !f.Hidden && f.Name != "help" {
			out = append(out, f)
		}
	}
	c.LocalFlags().VisitAll(add)
	c.InheritedFlags().VisitAll(add)
	return out
}

// anchor is GitHub's heading anchor for a command's section.
func anchor(c *cobra.Command) string {
	return strings.ReplaceAll(c.CommandPath(), " ", "-")
}

// escapeProse keeps <placeholders> visible in Markdown: outside code spans,
// < and > would otherwise be read as HTML.
func escapeProse(s string) string {
	parts := strings.Split(s, "`")
	for i := 0; i < len(parts); i += 2 {
		parts[i] = strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(parts[i])
	}
	return strings.Join(parts, "`")
}

func dedent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, "  ")
	}
	return strings.Join(lines, "\n")
}
