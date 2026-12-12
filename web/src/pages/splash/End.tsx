import { InkUnderline } from "./Ink";
import { Section } from "./primitives";
import { SplashCtas } from "./SplashCtas";

export function End({ onSignIn, redirecting }: { onSignIn: () => void; redirecting: boolean }) {
	return (
		<Section className="pt-[130px] pb-[120px] text-center">
			<h2 className="mx-auto mt-0 mb-0 text-[clamp(34px,4.4vw,56px)] leading-[1.02] font-medium tracking-[-0.045em] text-balance">
				Own your{" "}
				<span className="relative inline-block">
					cloud
					<InkUnderline className="absolute -bottom-[0.2em] -left-[2%] h-[0.32em] w-[104%] overflow-visible" />
				</span>
			</h2>
			<div className="mt-[30px]">
				<SplashCtas onSignIn={onSignIn} redirecting={redirecting} />
			</div>
		</Section>
	);
}
