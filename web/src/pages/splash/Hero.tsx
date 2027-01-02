import { AgentPrompt } from "./AgentPrompt";
import { Globe } from "./Globe";
import { InkUnderline } from "./Ink";
import { Wrap } from "./primitives";
import { SplashCtas } from "./SplashCtas";

export function Hero({ onSignIn, redirecting }: { onSignIn: () => void; redirecting: boolean }) {
	return (
		<section className="overflow-hidden pt-16 text-center">
			<Wrap>
				<AgentPrompt />
				<h1 className="mx-auto mt-7 mb-0 max-w-[1060px] text-[clamp(46px,7vw,96px)] leading-[0.98] font-medium tracking-[-0.055em] text-balance">
					Welcome to the{" "}
					<span className="relative inline-block text-brand">
						next generation
						<InkUnderline animated className="absolute inset-x-0 -bottom-[0.16em] h-[0.3em] w-full overflow-visible" />
					</span>{" "}
					of infrastructure.
				</h1>
				<p className="mx-auto mt-[26px] mb-0 max-w-[700px] text-[20px] text-balance text-fg2">
					100% open source. Deploy, scale and observe your apps on infrastructure you control.
				</p>
				<div className="mt-[30px]">
					<SplashCtas onSignIn={onSignIn} redirecting={redirecting} />
				</div>
			</Wrap>
			<Globe />
		</section>
	);
}
