import { type DataColumn } from "@/components/design/DataTable";
import { SoonTag } from "@/components/design/SoonTag";

import {
	Created,
	DeployedCell,
	ImageCell,
	LastDeployCell,
	Mono,
	NameCell,
	Regions,
	ReplicasCell,
	ReservationCell,
	StatusCell,
	TrafficCell,
	VersionCell,
} from "./cells";
import { RowActions } from "./RowActions";
import { isDraftRow, regionNames, rowName, type ListRow } from "./table";

function reservedColumn(memory: boolean): DataColumn<ListRow> {
	return {
		id: memory ? "reserved-memory" : "reserved-cpu",
		header: () => (
			<span title="Actual runtime pod reservations across all regions in the selected environment">
				{memory ? "Memory" : "CPU"}
			</span>
		),
		size: 170,
		minSize: 130,
		enableSorting: false,
		meta: { label: memory ? "Memory" : "CPU" },
		cell: ({ row }) => <ReservationCell row={row.original} memory={memory} />,
	};
}

function deployedMs(row: ListRow): number {
	return Math.max(0, ...[...row.cells.values()].map((cell) => cell.deployedMs));
}

/** The columns of the resources table, whose first column is headed `nameHeader`; status, version and replicas are the selected environment's. */
export function resourceColumns(nameHeader = "Resource"): DataColumn<ListRow>[] {
	return [
		{
			id: "status",
			header: "Status",
			size: 130,
			minSize: 96,
			maxSize: 220,
			accessorFn: (row) => (isDraftRow(row) ? undefined : row.cells.size),
			meta: { fit: true },
			cell: ({ row }) => <StatusCell row={row.original} />,
		},
		{
			id: "name",
			header: nameHeader,
			size: 220,
			minSize: 160,
			maxSize: 360,
			accessorFn: rowName,
			enableHiding: false,
			meta: { primary: true, fit: true },
			cell: ({ row }) => <NameCell row={row.original} />,
		},
		{
			id: "version",
			header: "Version",
			size: 120,
			minSize: 80,
			maxSize: 240,
			enableSorting: false,
			meta: { fit: true },
			cell: ({ row }) => <VersionCell row={row.original} />,
		},
		{
			id: "regions",
			header: "Region",
			size: 110,
			minSize: 80,
			maxSize: 200,
			accessorFn: (row) => regionNames(row)[0] ?? "",
			meta: { fit: true },
			cell: ({ row }) => <Regions row={row.original} />,
		},
		reservedColumn(false),
		reservedColumn(true),
		{
			id: "replicas",
			header: "Replicas",
			size: 92,
			minSize: 80,
			maxSize: 140,
			accessorFn: (row) => row.replicas?.min ?? 0,
			sortDescFirst: true,
			meta: { fit: true },
			cell: ({ row }) => <ReplicasCell row={row.original} />,
		},
		{
			id: "traffic",
			header: "Traffic, last hour",
			size: 116,
			minSize: 110,
			enableSorting: false,
			cell: ({ row }) => <TrafficCell row={row.original} />,
		},
		{
			id: "last",
			header: "Last deploy",
			size: 140,
			minSize: 100,
			maxSize: 200,
			enableSorting: false,
			meta: { fit: true },
			cell: ({ row }) => <LastDeployCell row={row.original} />,
		},
		{
			id: "deploy",
			header: "Deployed",
			accessorFn: deployedMs,
			sortDescFirst: true,
			size: 96,
			minSize: 72,
			maxSize: 120,
			meta: { fit: true, align: "end", cellClassName: "font-mono text-[12px] whitespace-nowrap text-fg3" },
			cell: ({ row }) => <DeployedCell row={row.original} />,
		},
		{
			id: "cost",
			header: "Est. cost",
			size: 90,
			minSize: 72,
			maxSize: 110,
			enableSorting: false,
			meta: { fit: true },
			cell: () => <SoonTag />,
		},
		{
			id: "address",
			header: "Address",
			size: 170,
			minSize: 100,
			maxSize: 300,
			meta: { fit: true, defaultHidden: true },
			cell: ({ row }) => <Mono text={row.original.address} />,
		},
		{
			id: "image",
			header: "Image",
			size: 200,
			minSize: 120,
			maxSize: 360,
			meta: { fit: true, defaultHidden: true },
			cell: ({ row }) => <ImageCell row={row.original} />,
		},
		{
			id: "created",
			header: "Created",
			size: 150,
			minSize: 100,
			maxSize: 200,
			accessorFn: (row) => row.createdMs,
			sortDescFirst: true,
			meta: { fit: true },
			cell: ({ row: { original: row } }) => (
				<Created ms={row.createdMs} by={isDraftRow(row) ? "" : row.resource.createdBy} />
			),
		},
		{
			id: "actions",
			cell: ({ row }) => <RowActions row={row.original} />,
			enableHiding: false,
			meta: { pinEnd: true },
		},
	];
}
