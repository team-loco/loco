import { expect, test } from "bun:test";

import { replicaOf, resourceWorkload } from "./replica";

test("names a replica by its pod name after its workload's", () => {
	const id = "0199b6c4-0000-7000-8000-000000000001";
	expect(replicaOf(`resource-${id}-5c9d7f456b-m7bpt`, resourceWorkload(id))).toBe("5c9d7f456b-m7bpt");
	expect(replicaOf(`resource-${id}-29012345-x7k2p`, `resource-${id}-29012345`)).toBe("x7k2p");
	expect(replicaOf("other-pod", resourceWorkload(id))).toBe("other-pod");
});
