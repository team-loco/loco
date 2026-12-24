// Package exposedport reads the port an application declares with EXPOSE, from its Dockerfile or
// from the image built from it.
package exposedport

import (
	"bytes"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/buildkit/frontend/dockerfile/shell"
)

var errNoStage = errors.New("the Dockerfile has no FROM")

// FromImage returns the lowest TCP port of an image config's exposed ports, or 0 when it has none.
func FromImage(exposed map[string]struct{}) int32 {
	return lowestTCP(maps.Keys(exposed))
}

// FromDockerfile returns the lowest TCP port that the image of the Dockerfile's last stage exposes,
// or 0 when there is none, including the ports of the earlier stages it is built from. Ports an
// external base image exposes are not in the Dockerfile and are not looked up.
func FromDockerfile(dockerfile []byte) (int32, error) {
	parsed, err := parser.Parse(bytes.NewReader(dockerfile))
	if err != nil {
		return 0, fmt.Errorf("parse Dockerfile: %w", err)
	}
	stages, globals, err := instructions.Parse(parsed.AST, nil)
	if err != nil {
		return 0, fmt.Errorf("parse Dockerfile: %w", err)
	}
	if len(stages) == 0 {
		return 0, errNoStage
	}
	reader := &stageReader{lex: shell.NewLex(parsed.EscapeToken), stages: stages, globals: variables{}}
	for _, global := range globals {
		if err = reader.args(global, reader.globals, nil); err != nil {
			return 0, err
		}
	}
	ports, _, err := reader.read(len(stages) - 1)
	if err != nil {
		return 0, err
	}
	return lowestTCP(slices.Values(ports)), nil
}

// variables are the values of ARG and ENV names.
type variables map[string]string

func (v variables) Get(name string) (string, bool) {
	value, ok := v[name]
	return value, ok
}

func (v variables) Keys() []string {
	return slices.Collect(maps.Keys(v))
}

type stageReader struct {
	lex     *shell.Lex
	stages  []instructions.Stage
	globals variables
}

// read returns the EXPOSE entries of the stage's image and its environment, which a stage built
// from it inherits.
func (r *stageReader) read(index int) ([]string, variables, error) {
	stage := r.stages[index]
	var ports []string
	env := variables{}
	// A stage is built only from an earlier one; its own name as its base is an external image.
	if base, ok := instructions.HasStage(r.stages[:index], stage.BaseName); ok {
		var err error
		if ports, env, err = r.read(base); err != nil {
			return nil, nil, err
		}
	}
	// scope also holds the ARGs, which the stages built from this one do not inherit.
	scope := maps.Clone(env)
	for _, command := range stage.Commands {
		switch c := command.(type) {
		case *instructions.ArgCommand:
			if err := r.args(*c, scope, env); err != nil {
				return nil, nil, err
			}
		case *instructions.EnvCommand:
			// Every value of one ENV reads the variables as they were before it.
			set := variables{}
			for _, pair := range c.Env {
				value, _, err := r.lex.ProcessWord(pair.Value, scope)
				if err != nil {
					return nil, nil, fmt.Errorf("expand ENV %s: %w", pair.Key, err)
				}
				set[pair.Key] = value
			}
			maps.Copy(scope, set)
			maps.Copy(env, set)
		case *instructions.ExposeCommand:
			for _, spec := range c.Ports {
				words, err := r.lex.ProcessWords(spec, scope)
				if err != nil {
					return nil, nil, fmt.Errorf("expand EXPOSE %s: %w", spec, err)
				}
				ports = append(ports, words...)
			}
		}
	}
	return ports, env, nil
}

// args sets the names an ARG declares: to its default, or to the value of the global ARG it repeats.
// An ENV of the same name wins.
func (r *stageReader) args(command instructions.ArgCommand, scope, env variables) error {
	for _, arg := range command.Args {
		if _, ok := env[arg.Key]; ok {
			continue
		}
		if arg.Value == nil {
			if value, ok := r.globals[arg.Key]; ok {
				scope[arg.Key] = value
			}
			continue
		}
		value, _, err := r.lex.ProcessWord(*arg.Value, scope)
		if err != nil {
			return fmt.Errorf("expand ARG %s: %w", arg.Key, err)
		}
		scope[arg.Key] = value
	}
	return nil
}

func lowestTCP(specs iter.Seq[string]) int32 {
	var lowest int32
	for spec := range specs {
		if port := tcpPort(spec); port != 0 && (lowest == 0 || port < lowest) {
			lowest = port
		}
	}
	return lowest
}

// tcpPort is the port of an EXPOSE entry such as 8080, 8080/tcp or 8000-8010, the first one of a
// range, or 0 when the entry is another protocol's or no port.
func tcpPort(spec string) int32 {
	ports, protocol, _ := strings.Cut(spec, "/")
	if protocol != "" && !strings.EqualFold(protocol, "tcp") {
		return 0
	}
	first, _, _ := strings.Cut(ports, "-")
	port, err := strconv.ParseUint(first, 10, 16)
	if err != nil {
		return 0
	}
	return int32(port)
}
