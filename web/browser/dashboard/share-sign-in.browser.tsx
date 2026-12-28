import { expect, onTestFinished, test, vi } from "vitest";
import { render } from "vitest-browser-react";

import { PENDING_LAYOUT_KEY } from "@/lib/shared-layout";

const signIn = vi.hoisted(() => vi.fn(async () => await new Promise<never>(() => {})));

// The app as it starts, signed out, with an API that only says so. Sign-in is never answered, so the page stays.
vi.mock("@/auth/connect-transport", async (importOriginal) => {
	const { Code, ConnectError, createRouterTransport } = await import("@connectrpc/connect");
	const { UserService } = await import("@gen/loco/user/v1/user_pb");
	return {
		...(await importOriginal<object>()),
		transport: createRouterTransport(({ service }) => {
			service(UserService, {
				whoAmI: () => {
					throw new ConnectError("signed out", Code.Unauthenticated);
				},
			});
		}),
		authClient: { startWebLogin: signIn },
	};
});

test("signing in from a layout link sends the API no layout", async () => {
	const address = location.href;
	onTestFinished(() => {
		history.replaceState(null, "", address);
		sessionStorage.clear();
	});
	history.replaceState(null, "", "/dashboard#layout=1.1.CgcKATEQAyIA");
	const { default: App } = await import("@/App");
	await render(<App />);
	await expect.poll(() => signIn.mock.calls.length).toBeGreaterThan(0);
	expect(signIn).toHaveBeenCalledWith({ redirectTo: "/dashboard", loginHint: "" });
	expect(sessionStorage.getItem(PENDING_LAYOUT_KEY)).toContain("#layout=1.1.CgcKATEQAyIA");
});
