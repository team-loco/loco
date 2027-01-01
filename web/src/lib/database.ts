import { DatabaseEngine } from "@gen/loco/database/v1/database_pb";

export const ENGINE_NAMES: Record<DatabaseEngine, string> = {
	[DatabaseEngine.UNSPECIFIED]: "Unknown",
	[DatabaseEngine.POSTGRESQL]: "PostgreSQL",
	[DatabaseEngine.REDIS]: "Redis",
	[DatabaseEngine.MONGODB]: "MongoDB",
};
