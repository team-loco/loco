import { createSerializer } from "nuqs";

import { FILTER_PARSERS, FILTER_URL_KEYS } from "@/pages/resources/table";

export interface RowFilter {
	status: string;
	type: string;
	region: string;
	query: string;
}

const serializeFilter = createSerializer(FILTER_PARSERS, { urlKeys: FILTER_URL_KEYS });

export function viewAllSearch(envName: string, filter: RowFilter): string {
	return serializeFilter(new URLSearchParams({ env: envName }), {
		query: filter.query.trim(),
		status: filter.status,
		region: filter.region,
		type: filter.type,
	});
}
