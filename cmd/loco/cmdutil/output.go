package cmdutil

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	outputText = "text"
	outputJSON = "json"
)

// AddOutputFlag adds -o/--output, which JSONOutput reads.
func AddOutputFlag(cmd *cobra.Command) {
	cmd.Flags().StringP("output", "o", outputText, "Output format (text, json)")
}

// JSONOutput reports whether the command was asked for JSON output.
func JSONOutput(cmd *cobra.Command) (bool, error) {
	output, err := cmd.Flags().GetString("output")
	if err != nil {
		return false, fmt.Errorf("error reading output flag: %w", err)
	}
	switch output {
	case outputText:
		return false, nil
	case outputJSON:
		return true, nil
	default:
		return false, fmt.Errorf("invalid output format %q: use text or json", output)
	}
}

// WriteJSON prints msg as one line of JSON, so a followed stream prints one object per line.
func WriteJSON(out io.Writer, msg proto.Message) error {
	data, err := protojson.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	_, err = fmt.Fprintln(out, string(data))
	return err
}
