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
	format := outputFormat(outputText)
	cmd.Flags().VarP(&format, "output", "o", "Output format (text, json)")
}

// JSONOutput reports whether the command was asked for JSON output.
func JSONOutput(cmd *cobra.Command) bool {
	return cmd.Flags().Lookup("output").Value.String() == outputJSON
}

// WriteJSON prints msg as one line of JSON.
func WriteJSON(out io.Writer, msg proto.Message) error {
	data, err := protojson.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	_, err = fmt.Fprintln(out, string(data))
	return err
}

// outputFormat is the value of -o/--output; parsing rejects anything but text and json.
type outputFormat string

func (f *outputFormat) String() string { return string(*f) }

func (*outputFormat) Type() string { return "format" }

func (f *outputFormat) Set(value string) error {
	if value != outputText && value != outputJSON {
		return fmt.Errorf("invalid output format %q: use text or json", value)
	}
	*f = outputFormat(value)
	return nil
}
