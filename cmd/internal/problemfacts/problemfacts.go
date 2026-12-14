// Package problemfacts words the numbers a problem or event reports.
package problemfacts

import (
	"fmt"
	"strconv"
	"strings"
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

// Sentence appends the numbers to a message in parentheses.
func Sentence(message, facts string) string {
	if facts == "" {
		return message
	}
	return strings.TrimSpace(message + " (" + facts + ")")
}
