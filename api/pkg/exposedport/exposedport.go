// Package exposedport reads the port a Dockerfile or an image declares with EXPOSE.
package exposedport

import (
	"iter"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// heredocWord matches the word that opens a heredoc, such as <<EOF, <<-EOF or 3<<"EOF".
var heredocWord = regexp.MustCompile(`^\d*<<-?["']?([^\s"'<]+)["']?$`)

// FromImage returns the lowest TCP port of an image config's exposed ports, or 0 when it has none.
func FromImage(exposed map[string]struct{}) int32 {
	return lowestTCP(maps.Keys(exposed))
}

// FromDockerfile returns the lowest TCP port number the last stage exposes, or 0; it reads no variables or base images.
func FromDockerfile(dockerfile string) int32 {
	var exposed, heredocs []string
	var instruction string
	continued := false
	for line := range strings.Lines(dockerfile) {
		line = strings.TrimSpace(line)
		if !continued && len(heredocs) > 0 {
			if line == heredocs[0] {
				heredocs = heredocs[1:]
			}
			continue
		}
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
		case "RUN", "COPY", "ADD":
			for _, word := range words {
				if opened := heredocWord.FindStringSubmatch(word); opened != nil {
					heredocs = append(heredocs, opened[1])
				}
			}
		}
	}
	return lowestTCP(slices.Values(exposed))
}

func lowestTCP(specs iter.Seq[string]) int32 {
	var lowest int32
	for spec := range specs {
		port := tcpPort(spec)
		if port == 0 {
			continue
		}
		if lowest == 0 || port < lowest {
			lowest = port
		}
	}
	return lowest
}

// tcpPort returns the first port of an EXPOSE entry such as 8080, 8080/tcp or 8000-8010, or 0 when it is not TCP.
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
