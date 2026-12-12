import { useQueryState } from "nuqs";
import { Navigate, useLocation } from "react-router";

import { useAuth } from "@/auth/AuthProvider";
import { signInOnClickState } from "@/auth/next";
import { useSignIn } from "@/auth/useSignIn";
import { AppLoading } from "@/context/AppLoader";
import { useMultiTenant } from "@/hooks/useMultiTenant";

import { Architecture } from "./splash/Architecture";
import { Compare } from "./splash/Compare";
import { End } from "./splash/End";
import { Hero } from "./splash/Hero";
import { SelfHost } from "./splash/SelfHost";
import { SplashFooter } from "./splash/SplashFooter";
import { SplashNav } from "./splash/SplashNav";
import { Start } from "./splash/Start";
import { Telemetry } from "./splash/Telemetry";
import { Tour } from "./splash/Tour";

export function Splash() {
	const { isAuthenticated, isPending } = useAuth();
	const { signIn, redirecting } = useSignIn();
	const [loginHint] = useQueryState("login_hint");
	const multiTenant = useMultiTenant();
	const { search } = useLocation();

	if (isAuthenticated) {
		return <Navigate to="/dashboard" replace />;
	}

	if (isPending || multiTenant === undefined) {
		return <AppLoading />;
	}

	// Log out lands here, so sign-in waits for a click.
	if (!multiTenant) {
		return <Navigate to={{ pathname: "/login", search }} replace state={signInOnClickState} />;
	}

	const startSignIn = () => {
		void signIn(null, loginHint);
	};

	return (
		<div className="flex min-h-screen flex-col overflow-x-clip bg-background text-[15px] leading-normal text-foreground">
			<SplashNav onSignIn={startSignIn} redirecting={redirecting} />
			<Hero onSignIn={startSignIn} redirecting={redirecting} />
			<Tour />
			<Architecture />
			<Telemetry />
			<Compare />
			<SelfHost />
			<Start />
			<End onSignIn={startSignIn} redirecting={redirecting} />
			<SplashFooter />
		</div>
	);
}
