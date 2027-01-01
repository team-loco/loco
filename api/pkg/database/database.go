// Package database lists the databases Loco sets up and how each one runs.
package database

import (
	"fmt"
	"maps"
	"strings"

	"github.com/team-loco/loco/api/pkg/varref"
	databasev1 "github.com/team-loco/loco/gen/go/loco/database/v1"
)

// The public images new databases run. Renovate moves the digests within a major version: another major
// version cannot read the files of the one before.
const (
	postgresImage = "postgres:18@sha256:6ffe8a1f493d046f17c6ba72238347d9b9c63bf90d1dd385ecee394942eaf8bc"
	redisImage    = "redis:8@sha256:1a83f8503a70bf0197c8a1dbf96a12ade5954714e9170955cc6e9159431b7a71"
	mongoImage    = "mongo:8@sha256:34be06c7f5c32c92e765027e9a06b6dd7765906e724a809e3e988155695bf236"
)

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
		Engine: databasev1.DatabaseEngine_DATABASE_ENGINE_POSTGRESQL, Image: postgresImage,
		Port: 5432, Folder: "/var/lib/postgresql", User: dataUser,
		CPU: "500m", Memory: "1Gi", DiskGiB: 10,
		passwordVariable:   "POSTGRES_PASSWORD",
		connectionVariable: "DATABASE_URL",
		connection:         "postgresql://postgres:%s@%s:%s/postgres",
	},
	{
		Engine: databasev1.DatabaseEngine_DATABASE_ENGINE_REDIS, Image: redisImage,
		Port: 6379, Folder: "/data", User: dataUser,
		CPU: "100m", Memory: "256Mi", DiskGiB: 1,
		Args:               []string{"redis-server", "--appendonly", "yes", "--requirepass", "$(REDIS_PASSWORD)"},
		passwordVariable:   "REDIS_PASSWORD",
		connectionVariable: "REDIS_URL",
		connection:         "redis://default:%s@%s:%s",
	},
	{ //nolint:gosec // a template without a password
		Engine: databasev1.DatabaseEngine_DATABASE_ENGINE_MONGODB, Image: mongoImage,
		Port: 27017, Folder: "/data/db", User: dataUser,
		CPU: "500m", Memory: "1Gi", DiskGiB: 10,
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
