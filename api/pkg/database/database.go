// Package database lists the databases Loco sets up and how each one runs.
package database

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/team-loco/loco/api/pkg/varref"
	databasev1 "github.com/team-loco/loco/gen/go/loco/database/v1"
)

//go:embed images.json
var imagesFile []byte

// images are the public images new databases run, by engine.
var images = readImages()

func readImages() map[string]string {
	var read map[string]string
	if err := json.Unmarshal(imagesFile, &read); err != nil {
		panic(fmt.Sprintf("read images.json: %v", err))
	}
	return read
}

// dataUser owns the files in each of the images.
const dataUser = 999

// Engine is how a database runs and how others connect to it.
type Engine struct {
	Engine databasev1.DatabaseEngine
	Image  string
	Port   int32
	// Folder is where the image keeps its files, and User the one it runs as.
	Folder string
	User   int64
	// Args replaces the image's command. Kubernetes fills in $(NAME) from the variables.
	Args []string
	// CPU, Memory and DiskGiB are the sizes a new database starts with.
	CPU, Memory string
	DiskGiB     int32

	env map[string]string
	// passwordVariable is the variable the image reads the password from.
	passwordVariable string
	// connectionVariable holds the connection string, which connection builds from the password, host and port.
	connectionVariable string
	connection         string
}

// Engines lists the engines in the order clients show them.
var Engines = []Engine{
	{ //nolint:gosec // a template without a password
		Engine: databasev1.DatabaseEngine_DATABASE_ENGINE_POSTGRESQL, Image: images["postgresql"],
		Port: 5432, Folder: "/var/lib/postgresql", User: dataUser,
		CPU: "500m", Memory: "1Gi", DiskGiB: 10,
		passwordVariable:   "POSTGRES_PASSWORD",
		connectionVariable: "DATABASE_URL",
		connection:         "postgresql://postgres:%s@%s:%s/postgres",
	},
	{
		Engine: databasev1.DatabaseEngine_DATABASE_ENGINE_REDIS, Image: images["redis"],
		Port: 6379, Folder: "/data", User: dataUser,
		CPU: "100m", Memory: "256Mi", DiskGiB: 1,
		// Redis refuses writes at three quarters of its memory; the rest is for its buffers.
		Args: []string{
			"redis-server", "--appendonly", "yes", "--maxmemory", "192mb", "--requirepass", "$(REDIS_PASSWORD)",
		},
		passwordVariable:   "REDIS_PASSWORD",
		connectionVariable: "REDIS_URL",
		connection:         "redis://default:%s@%s:%s",
	},
	{ //nolint:gosec // a template without a password
		Engine: databasev1.DatabaseEngine_DATABASE_ENGINE_MONGODB, Image: images["mongodb"],
		Port: 27017, Folder: "/data/db", User: dataUser,
		CPU: "500m", Memory: "1Gi", DiskGiB: 10,
		// --quiet leaves out a log line for each health check.
		Args:               []string{"mongod", "--quiet"},
		env:                map[string]string{"MONGO_INITDB_ROOT_USERNAME": "root"},
		passwordVariable:   "MONGO_INITDB_ROOT_PASSWORD",
		connectionVariable: "MONGO_URL",
		connection:         "mongodb://root:%s@%s:%s/?authSource=admin",
	},
}

// Version is the image's tag.
func (e Engine) Version() string {
	tagged, _, _ := strings.Cut(e.Image, "@")
	_, tag, _ := strings.Cut(tagged, ":")
	return tag
}

// Env is the variables of the database whose service has the slug and whose password the secret holds.
func (e Engine) Env(slug, secret string) map[string]string {
	password := varref.Ref{Source: varref.Secrets, Key: secret}.String()
	host := varref.Ref{Source: slug, Key: varref.PrivateHost}.String()
	port := varref.Ref{Source: slug, Key: varref.Port}.String()
	env := map[string]string{
		e.passwordVariable:   password,
		e.connectionVariable: fmt.Sprintf(e.connection, password, host, port),
	}
	maps.Copy(env, e.env)
	return env
}
