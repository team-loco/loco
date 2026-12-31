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
	{ icon: ServiceMapIcon.WEB, label: "Web app", Icon: AppWindowIcon, color: "text-(--icon-web)" },
	{ icon: ServiceMapIcon.API, label: "API", Icon: WebhookIcon, color: "text-(--icon-api)" },
	{ icon: ServiceMapIcon.WORKER, label: "Worker", Icon: CogIcon, color: "text-(--icon-worker)" },
	{ icon: ServiceMapIcon.PROXY, label: "Proxy", Icon: ShuffleIcon, color: "text-(--icon-proxy)" },
	{ icon: ServiceMapIcon.DATABASE, label: "Database", Icon: DatabaseIcon, color: "text-(--icon-database)" },
	{ icon: ServiceMapIcon.CACHE, label: "Cache", Icon: ZapIcon, color: "text-(--icon-cache)" },
	{ icon: ServiceMapIcon.QUEUE, label: "Queue", Icon: LayersIcon, color: "text-(--icon-queue)" },
];
