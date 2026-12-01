import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { FakeApi } from "../fixture";

export function systemApi(scope = Scope.READ) {
	return new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-reader", name: "Reader" } }) })
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope }] }) })
		.on(OrgService, { listUserOrgs: () => ({ orgs: [] }) })
		.on(ConfigService, {
			getConfig: () => ({ systemRetentionDays: 7, historyRetention: { events: { seconds: 604800n } } }),
		});
}
