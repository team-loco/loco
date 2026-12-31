import { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import {
	AppWindowIcon,
	CogIcon,
	DatabaseIcon,
	LayersIcon,
	ServerIcon,
	ShuffleIcon,
	WebhookIcon,
	ZapIcon,
	type LucideIcon,
} from "lucide-react";

/** The icons a service can have, in the order they are offered. The default one has no color of its own. */
export const SERVICE_ICONS: readonly { icon: ServiceMapIcon; label: string; Icon: LucideIcon; color?: string }[] = [
	{ icon: ServiceMapIcon.SERVICE, label: "Service", Icon: ServerIcon },
	{ icon: ServiceMapIcon.WEB, label: "Web app", Icon: AppWindowIcon, color: "text-(--series-0)" },
	{ icon: ServiceMapIcon.API, label: "API", Icon: WebhookIcon, color: "text-(--series-1)" },
	{ icon: ServiceMapIcon.WORKER, label: "Worker", Icon: CogIcon, color: "text-(--series-3)" },
	{ icon: ServiceMapIcon.PROXY, label: "Proxy", Icon: ShuffleIcon, color: "text-(--series-2)" },
	{ icon: ServiceMapIcon.DATABASE, label: "Database", Icon: DatabaseIcon, color: "text-(--series-4)" },
	{ icon: ServiceMapIcon.CACHE, label: "Cache", Icon: ZapIcon, color: "text-(--series-6)" },
	{ icon: ServiceMapIcon.QUEUE, label: "Queue", Icon: LayersIcon, color: "text-(--series-5)" },
];
