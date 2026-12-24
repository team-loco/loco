// Package exposedport reads the port an application declares with EXPOSE, from its Dockerfile or
// from the image built from it.
package exposedport

import (
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// FromImage returns the lowest TCP port of an image config's exposed ports, or 0 when it has none.
func FromImage(exposed map[string]struct{}) int32 {
	return lowestTCP(maps.Keys(exposed))
}

// FromDockerfile returns the lowest TCP port the Dockerfile's last stage exposes as a number, or 0
// when it has none. Variables and the ports of the stage's base are not read.
func FromDockerfile(dockerfile string) int32 {
	var exposed []string
	var instruction string
	continued := false
	for line := range strings.Lines(dockerfile) {
		line = strings.TrimSpace(line)
		// Docker drops blank and comment lines inside a continued instruction.
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		text, more := strings.CutSuffix(line, `\`)
		words := strings.Fields(text)
		if !continued && len(words) > 0 {
			instruction, words = strings.ToUpper(words[0]), words[1:]
		}
		continued = more
		switch instruction {
		case "FROM":
			exposed = nil
		case "EXPOSE":
			exposed = append(exposed, words...)
		}
	}
	return lowestTCP(slices.Values(exposed))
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
