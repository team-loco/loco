import type { ReactNode } from "react";
import { expect, test } from "bun:test";

import { textOf } from "@/lib/node-text";
import { derivedSlugError, nameError, slug, slugProblem } from "./slug";

const slugCases = (await Bun.file(
	new URL("../../../internal/locofile/testdata/slug.json", import.meta.url),
).json()) as {
	input: string;
	want: { slug: string; label: boolean };
}[];
const serviceNameCases = (await Bun.file(
	new URL("../../../k8sapi/v1alpha1/testdata/private-service-names.json", import.meta.url),
).json()) as { input: string; want: boolean }[];

test("slug matches the API's slug of a name", () => {
	expect(slugCases.length).toBeGreaterThan(0);
	for (const { input, want } of slugCases) {
		expect({ input, slug: slug(input) }).toEqual({ input, slug: want.slug });
		const problem = slugProblem(slug(input));
		expect({ input, label: problem === null || problem === "reserved" }).toEqual({ input, label: want.label });
	}
});

test("a service name is a DNS label that is not reserved, as the API decides", () => {
	expect(serviceNameCases.length).toBeGreaterThan(0);
	for (const { input, want } of serviceNameCases) {
		expect({ input, ok: slugProblem(input) === null }).toEqual({ input, ok: want });
	}
});

test("nameError follows the API's name rules", () => {
	const nameErr = (name: string, taken = new Set<string>()): ReactNode => nameError(name, taken);
	for (const blank of ["", "   "]) expect(textOf(nameErr(blank))).toBe("Enter a name");
	for (const ok of ["QA Echo", "🚀rocket", " web ", "🚀".repeat(63)]) expect(nameErr(ok)).toBeNull();
	expect(textOf(nameErr("x".repeat(64)))).toBe("Use at most 63 characters");
	expect(textOf(nameErr(" QA Echo ", new Set(["QA Echo"])))).toBe("QA Echo already exists in this workspace");
});

test("derivedSlugError rejects names whose slug the API refuses", () => {
	const err = (name: string, taken = new Set<string>()): ReactNode => derivedSlugError(name, taken);
	for (const ok of ["QA Echo", "🚀 Rocket", "Café Orders", "x".repeat(63)]) expect(err(ok)).toBeNull();
	for (const noLetter of ["🚀", "!!!", "日本"]) expect(textOf(err(noLetter))).toBe("Include a letter from a to z");
	for (const digitLed of ["3D Viewer", "7", "1-web"])
		expect(textOf(err(digitLed))).toBe("Start the name with a letter");
	expect(textOf(err(" Localhost "))).toBe("Localhost is reserved");
	expect(textOf(err("My-App", new Set(["my-app"])))).toBe("Too close to an existing name in this workspace");
});
