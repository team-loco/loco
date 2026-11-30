import { Link } from "react-router";
import { deploymentMessage } from "@/hooks/deployment-watch";
import { CellText, type DataColumn } from "@/components/design/DataTable";
import {
	DeploymentActor,
	DeploymentId,
	DeploymentWhen,
	DeploymentStatusCell,
	DeploymentRegionsCell,
	DeploymentMessageCell,
	DEPLOYMENT_TIME_CELL,
} from "@/components/design/DeploymentOrigin";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";

export interface DeploymentRow {
	deployment: Deployment;
}

export function deploymentColumns(hrefOf: (row: DeploymentRow) => string, nowMs: number): DataColumn<DeploymentRow>[] {
	return [
		{
			id: "status",
			header: "Status",
			size: 120,
			minSize: 90,
			meta: { fit: true, fitMax: 120 },
			cell: ({ row: { original: r } }) => <DeploymentStatusCell deployment={r.deployment} />,
		},
		{
			id: "resource",
			header: "Resource",
			size: 160,
			minSize: 90,
			meta: { primary: true, fit: true, fitMax: 160 },
			cell: ({ row: { original: r } }) => (
				<CellText
					text={r.deployment.resourceName}
					render={<Link to={hrefOf(r)} />}
					className="text-[14px] font-medium text-foreground"
				/>
			),
		},
		{
			id: "region",
			header: "Region",
			size: 110,
			minSize: 80,
			meta: { fit: true, fitMax: 110 },
			cell: ({ row: { original: r } }) => <DeploymentRegionsCell deployment={r.deployment} />,
		},
		{
			id: "deployment",
			header: "Deployment",
			size: 130,
			minSize: 90,
			meta: { fit: true, fitMax: 130 },
			cell: ({ row: { original: r } }) => <DeploymentId deployment={r.deployment} />,
		},
		{
			id: "actor",
			header: "Deployed by",
			size: 170,
			minSize: 90,
			meta: { fit: true, fitMax: 170 },
			cell: ({ row: { original: r } }) => <DeploymentActor deployment={r.deployment} />,
		},
		{
			id: "message",
			header: "Message",
			size: 90,
			minSize: 90,
			meta: { grow: true },
			cell: ({ row: { original: r } }) => <DeploymentMessageCell message={deploymentMessage(r.deployment)} />,
		},
		{
			id: "when",
			header: "When",
			size: 80,
			minSize: 64,
			meta: {
				fit: true,
				fitMax: 80,
				align: "end",
				cellClassName: DEPLOYMENT_TIME_CELL,
			},
			cell: ({ row: { original: r } }) => <DeploymentWhen deployment={r.deployment} nowMs={nowMs} />,
		},
	];
}
