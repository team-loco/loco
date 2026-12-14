import { expect, test } from "bun:test";
import { Fragment, createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";

import { bodyParts, jsonPreview } from "./format";

function renderBody(body: string, words: string[] = []): string {
	const parts = bodyParts(body, words);
	return renderToStaticMarkup(createElement(Fragment, null, parts));
}

test("terminal styles do not obscure the log message or its search highlight", () => {
	const body =
		'\u001b[2m2026-10-16T07:58:42Z\u001b[0m \u001b[32mINFO\u001b[0m Track\u001b[3ming ID Created\u001b[0m tracking_id=\u001b[38;2;90;20;10m"order-123"\u001b[0m';
	const html = renderBody(body, ["Tracking"]);
	expect(html).not.toContain("\u001b");
	expect(html).not.toContain("[32m");
	expect(html).toContain(">Tracking</mark>");
	expect(html).toContain(" ID Created");
	expect(html).toContain("order-123");
});

test("log rendering preserves literal bracket text, newlines and HTML escaping", () => {
	const html = renderBody("literal [32m stays\n日本語 <script>message</script>");
	expect(html).toContain("literal [32m stays\n日本語 &lt;script&gt;message&lt;/script&gt;");
	expect(renderBody("")).toBe("");
});

test("colon RGB styles, C1 styles and a default reset leave readable text", () => {
	const html = renderBody("\u001b[38:2::90:20:10mcolor\u001b[m \u009b1mbold\u009b0m");
	expect(html).toBe("color bold");
});

test("structured log previews color scalar types and retain query matches", () => {
	const parts = jsonPreview({ msg: "Request complete", status: 200, method: "GET", cached: true, error: null }, [
		"GET",
		"status",
	]);
	const html = renderToStaticMarkup(createElement(Fragment, null, parts));
	expect(html).toContain("text-(--sh-property)");
	expect(html).toContain("text-(--sh-class)");
	expect(html).toContain("text-(--sh-keyword)");
	expect(html).toContain("text-(--sh-string)");
	expect(html).toContain(">GET</mark>");
	expect(html).toContain(">status</mark>");
});

test("search highlights mark whole words, ignoring the case of A to Z only", () => {
	expect(renderBody("CAFÉ café", ["café"])).toBe(
		'CAFÉ <mark class="rounded-[2px] bg-[rgba(234,179,8,0.35)] px-px text-inherit">café</mark>',
	);
	expect(renderBody("\u212A k", ["k"])).toBe(
		'\u212A <mark class="rounded-[2px] bg-[rgba(234,179,8,0.35)] px-px text-inherit">k</mark>',
	);
});

test("search highlights mark whole words", () => {
	const html = renderBody("Timeout after timeouts; 100% of 1000%; café_東京", ["timeout", "100%", "東京"]);
	expect(html).toBe(
		'<mark class="rounded-[2px] bg-[rgba(234,179,8,0.35)] px-px text-inherit">Timeout</mark> after timeouts; <mark class="rounded-[2px] bg-[rgba(234,179,8,0.35)] px-px text-inherit">100%</mark> of 1000%; café_<mark class="rounded-[2px] bg-[rgba(234,179,8,0.35)] px-px text-inherit">東京</mark>',
	);
});
