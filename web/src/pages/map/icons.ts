import { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import {
	AppWindowIcon,
	CogIcon,
	DoorOpenIcon,
	KeyRoundIcon,
	SearchIcon,
	ServerIcon,
	ShuffleIcon,
	WebhookIcon,
	type LucideIcon,
} from "lucide-react";

/** The icons a service can have, in the order they are offered. */
export const SERVICE_ICONS: readonly { icon: ServiceMapIcon; label: string; Icon: LucideIcon }[] = [
	{ icon: ServiceMapIcon.SERVICE, label: "Service", Icon: ServerIcon },
	{ icon: ServiceMapIcon.WEB, label: "Web app", Icon: AppWindowIcon },
	{ icon: ServiceMapIcon.API, label: "API", Icon: WebhookIcon },
	{ icon: ServiceMapIcon.WORKER, label: "Worker", Icon: CogIcon },
	{ icon: ServiceMapIcon.PROXY, label: "Proxy", Icon: ShuffleIcon },
	{ icon: ServiceMapIcon.GATEWAY, label: "Gateway", Icon: DoorOpenIcon },
	{ icon: ServiceMapIcon.AUTH, label: "Auth", Icon: KeyRoundIcon },
	{ icon: ServiceMapIcon.SEARCH, label: "Search", Icon: SearchIcon },
];
