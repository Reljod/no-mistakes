package main

import (
	"fmt"
	"os"
)

// runAgy handles invocations under the "agy" name. The real agy CLI outputs
// plain text when run with --print, so the fake mirrors that: it prints the
// scenario action's text (or structured JSON) to stdout as plain text.
//
// When a schema is requested, agy.go embeds the schema requirement directly
// in the prompt text (same strategy as pi), so the fake just emits the
// structured JSON as its text body.
func runAgy(args []string, scenario *Scenario) int {
	prompt := extractAgyPrompt(args)
	logInvocation("agy", prompt, args)

	action := scenario.Match(prompt)
	if err := applyAction(action); err != nil {
		return 1
	}

	// Emit plain text: structured JSON when a schema was embedded in the
	// prompt, otherwise the scenario's human text.
	var body string
	if action.hasStructuredOutput() {
		body = string(action.structuredJSON())
	} else {
		body = action.textOrDefault()
	}

	fmt.Fprintln(os.Stdout, body)
	return 0
}

// extractAgyPrompt scans argv for the value following --print or -p, matching
// agy's actual flag set.
func extractAgyPrompt(args []string) string {
	flagsWithValues := map[string]bool{
		"--model":    true,
		"--log-file": true,
		"--add-dir":  true,
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-p", "--print", "--prompt":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if flagsWithValues[args[i]] {
			i++ // skip the value
		}
	}
	fmt.Fprintln(os.Stderr, "fakeagent: agy prompt missing (no --print found)")
	return ""
}
