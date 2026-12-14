// Package problemfacts words a problem for the terminal: its message, its cause and the numbers it reports.
package problemfacts

import (
	"fmt"
	"strconv"
	"strings"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

// Text is the numbers as one phrase, such as "exit code 2, 0 of 2 restarts"; empty when none is set.
func Text(exitCode, restarts, maxRestarts *int32) string {
	var facts []string
	if exitCode != nil {
		facts = append(facts, fmt.Sprintf("exit code %d", *exitCode))
	}
	if restarts != nil {
		count := strconv.Itoa(int(*restarts))
		if maxRestarts != nil {
			count += fmt.Sprintf(" of %d", *maxRestarts)
		}
		facts = append(facts, count+" restarts")
	}
	return strings.Join(facts, ", ")
}

// Of is the numbers of a problem or activity entry as one phrase; empty when it has none.
func Of(facts *deploymentv1.ProblemFacts) string {
	if facts == nil {
		return ""
	}
	return Text(facts.ExitCode, facts.Restarts, facts.MaxRestarts)
}

// Line is a message followed by its cause and, in parentheses, its numbers. A message that ends in a
// full stop is followed by the cause as it is; any other message takes a colon first.
func Line(message, cause, numbers string) string {
	line := message
	switch {
	case cause == "":
	case strings.HasSuffix(message, "."):
		line += " " + cause
	default:
		line += ": " + cause
	}
	if numbers != "" {
		line += " (" + numbers + ")"
	}
	return line
}
