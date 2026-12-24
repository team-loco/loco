package exposedport_test

import (
	"testing"

	"github.com/team-loco/loco/api/pkg/exposedport"
)

func TestFromDockerfile(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		dockerfile string
		want       int32
	}{
		"port":                {"FROM alpine\nEXPOSE 8080\n", 8080},
		"windows line ends":   {"FROM alpine\r\nEXPOSE 8080\r\n", 8080},
		"any case":            {"from alpine\n  expose 8080/TCP\n", 8080},
		"lowest of many":      {"FROM alpine\nEXPOSE 10000 8080\nEXPOSE 9000\n", 8080},
		"skips udp":           {"FROM alpine\nEXPOSE 53/udp 8053\n", 8053},
		"only udp":            {"FROM alpine\nEXPOSE 53/udp\n", 0},
		"range":               {"FROM alpine\nEXPOSE 8000-8010\n", 8000},
		"out of range":        {"FROM alpine\nEXPOSE 0 70000\n", 0},
		"continued line":      {"FROM alpine\nEXPOSE \\\n  # web\n\n  3000\\\n  2000/udp\nCMD 80\n", 3000},
		"no EXPOSE":           {"FROM alpine\n# EXPOSE 8080\nRUN echo EXPOSE 80\n", 0},
		"in another command":  {"FROM alpine\nRUN echo \\\nEXPOSE 80\n", 0},
		"variable":            {"FROM alpine\nENV PORT=3000\nEXPOSE $PORT\n", 0},
		"default of variable": {"FROM alpine\nEXPOSE ${PORT:-3000}\n", 0},
		"number and variable": {"FROM alpine\nEXPOSE $PORT 8080\n", 8080},
		"last stage":          {"FROM node AS build\nEXPOSE 5173\nFROM nginx\nEXPOSE 8080\n", 8080},
		"earlier stage only":  {"FROM node AS base\nEXPOSE 3000\nFROM base\nCMD [\"x\"]\n", 0},
		"from in heredoc":     {"FROM python\nEXPOSE 8000\nRUN <<EOF python3\nfrom pathlib import Path\nEOF\n", 8000},
		"expose in heredoc":   {"FROM alpine\nCOPY <<-'EOF' /note\n\texpose 9999\n\tEOF\nEXPOSE 8080\nCMD x\n", 8080},
		"two heredocs":        {"FROM alpine\nCOPY <<A <<\"B\" /d/\nfrom x\nA\nexpose 1\nB\nEXPOSE 8080\n", 8080},
		"heredoc over lines":  {"FROM alpine\nRUN cat <<EOF \\\n  > /x\nexpose 1\nEOF\nEXPOSE 8080\n", 8080},
		"shift, not heredoc":  {"FROM alpine\nRUN echo $((1 << 2))\nEXPOSE 8080\n", 8080},
		"another file":        {"package main\n", 0},
		"empty":               {"", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := exposedport.FromDockerfile(tt.dockerfile); got != tt.want {
				t.Errorf("port = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestFromImage(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		exposed map[string]struct{}
		want    int32
	}{
		"none":     {nil, 0},
		"lowest":   {map[string]struct{}{"8443/tcp": {}, "8080/tcp": {}, "9090/tcp": {}}, 8080},
		"tcp only": {map[string]struct{}{"53/udp": {}, "8053": {}}, 8053},
	} {
		if got := exposedport.FromImage(tt.exposed); got != tt.want {
			t.Errorf("%s: port = %d, want %d", name, got, tt.want)
		}
	}
}
