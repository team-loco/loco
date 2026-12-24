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
		"port":            {"FROM alpine\nEXPOSE 8080\n", 8080},
		"tcp":             {"FROM alpine\nexpose 8080/TCP\n", 8080},
		"lowest of many":  {"FROM alpine\nEXPOSE 10000 8080\nEXPOSE 9000\n", 8080},
		"skips udp":       {"FROM alpine\nEXPOSE 53/udp 8053\n", 8053},
		"range":           {"FROM alpine\nEXPOSE 8000-8010\n", 8000},
		"continued line":  {"FROM alpine\nEXPOSE \\\n  # web\n  3000\n", 3000},
		"none":            {"FROM alpine\n# EXPOSE 8080\nRUN echo EXPOSE 80\n", 0},
		"heredoc":         {"FROM alpine\nRUN <<EOF\nEXPOSE 80\nEOF\n", 0},
		"only udp":        {"FROM alpine\nEXPOSE 53/udp\n", 0},
		"out of range":    {"FROM alpine\nEXPOSE 0 70000\n", 0},
		"env":             {"FROM alpine\nENV PORT=3000\nEXPOSE $PORT\n", 3000},
		"arg":             {"FROM alpine\nARG PORT=3000\nEXPOSE ${PORT}/tcp\n", 3000},
		"global arg":      {"ARG PORT=3000\nFROM alpine\nARG PORT\nEXPOSE $PORT\n", 3000},
		"undeclared arg":  {"ARG PORT=3000\nFROM alpine\nEXPOSE $PORT\n", 0},
		"env over arg":    {"FROM alpine\nENV PORT=3000\nARG PORT=4000\nEXPOSE $PORT\n", 3000},
		"default value":   {"FROM alpine\nEXPOSE ${PORT:-5000}\n", 5000},
		"unset":           {"FROM alpine\nARG PORT\nEXPOSE $PORT\n", 0},
		"last stage only": {"FROM node AS build\nEXPOSE 5173\nFROM nginx\nCOPY --from=build /a /b\n", 0},
		"inherited":       {"FROM node AS base\nENV PORT=3000\nEXPOSE $PORT\nFROM base\nCMD [\"x\"]\n", 3000},
		"inherited env":   {"FROM node AS base\nENV PORT=3000\nFROM base\nEXPOSE $PORT\n", 3000},
		"own and base":    {"FROM node AS base\nEXPOSE 3000\nFROM base\nEXPOSE 4000\n", 3000},
		"named as base":   {"FROM nginx AS nginx\nEXPOSE 8080\n", 8080},
		"arg stays in stage": {
			"FROM node AS base\nARG PORT=3000\nFROM base\nEXPOSE $PORT\n", 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := exposedport.FromDockerfile([]byte(tt.dockerfile))
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("port = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestFromDockerfileRefusesAnotherFile(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "package main\n", "EXPOSE 8080\n"} {
		if port, err := exposedport.FromDockerfile([]byte(text)); err == nil || port != 0 {
			t.Errorf("FromDockerfile(%q) = %d, %v; want an error", text, port, err)
		}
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
