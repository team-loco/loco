import { getOption } from "@bufbuild/protobuf";
import { createConnectQueryKey, useMutation, useQuery } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { getScopes } from "@gen/loco/token/v1/token-TokenService_connectquery";
import { createWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { useRef, useState } from "react";
import { toast } from "@/lib/toast";

import { field } from "@gen/buf/validate/validate_pb";
import { createOrg, listUserOrgs } from "@gen/loco/org/v1/org-OrgService_connectquery";
import { CreateOrgRequestSchema } from "@gen/loco/org/v1/org_pb";

import { useAuth } from "@/auth/AuthProvider";
import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { toastConnectError } from "@/lib/error-handler";
import { InlineCode, withCode } from "@/components/design/InlineCode";

const nameRules = getOption(CreateOrgRequestSchema.field.name, field).type;
if (nameRules.case !== "string") throw new Error("Organization name must have string validation rules");
const maxNameLength = Number(nameRules.value.maxLen);

export function CreateOrgDialog({
	open,
	onOpenChange,
	onSuccess,
}: {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	onSuccess: (orgId: string, workspaceId: string) => void;
}) {
	const { user } = useAuth();
	const [orgName, setOrgName] = useState("");
	const nameRef = useRef<HTMLInputElement>(null);
	const orgMutation = useMutation(createOrg);
	const workspaceMutation = useMutation(createWorkspace);
	const queryClient = useQueryClient();
	const isPending = orgMutation.isPending || workspaceMutation.isPending;
	const trimmed = orgName.trim();
	const named = useQuery(
		listUserOrgs,
		{ userId: user?.id ?? "", name: trimmed, pageSize: 1 },
		{ enabled: open && user !== null && trimmed !== "" },
	);
	const taken = (named.data?.orgs.length ?? 0) > 0;

	const nameError =
		trimmed === "" ? null : Array.from(trimmed).length > maxNameLength ? (
			`Use at most ${maxNameLength.toString()} characters.`
		) : orgMutation.data === undefined && taken ? (
			<>
				<InlineCode>{trimmed}</InlineCode> is taken.
			</>
		) : null;

	const submit = async () => {
		if (trimmed === "" || nameError !== null || isPending) return;
		let orgId = orgMutation.data?.orgId;
		try {
			orgId ??= (await orgMutation.mutateAsync({ name: trimmed })).orgId;
			const { workspaceId } = await workspaceMutation.mutateAsync({ orgId, name: "default" });
			// The organization's page needs it in the list, with the role its creator holds on it.
			await Promise.all([
				queryClient.invalidateQueries({
					queryKey: createConnectQueryKey({ schema: listUserOrgs, cardinality: undefined }),
				}),
				queryClient.invalidateQueries({
					queryKey: createConnectQueryKey({ schema: getScopes, cardinality: undefined }),
				}),
			]);
			toast.success(withCode`Created ${trimmed}`, { description: "With a default workspace" });
			handleOpenChange(false);
			onSuccess(orgId, workspaceId);
		} catch (error) {
			toastConnectError(
				error,
				orgId === undefined ? "Failed to create organization" : "Failed to create default workspace",
			);
		}
	};

	const handleOpenChange = (next: boolean) => {
		if (isPending) {
			return;
		}
		if (!next) {
			setOrgName("");
			orgMutation.reset();
			workspaceMutation.reset();
		}
		onOpenChange(next);
	};

	return (
		<Dialog open={open} onOpenChange={handleOpenChange}>
			<DialogContent title="New organization" initialFocus={nameRef}>
				<form
					onSubmit={(e) => {
						e.preventDefault();
						void submit();
					}}
					className="flex min-h-0 flex-col"
				>
					<DialogBody>
						<Field label="Name" error={nameError}>
							<Input
								ref={nameRef}
								value={orgName}
								onChange={(e) => {
									setOrgName(e.target.value);
								}}
								placeholder="acme"
								className="font-mono"
								disabled={isPending || orgMutation.data !== undefined}
							/>
						</Field>
					</DialogBody>
					<DialogFooter>
						<Button
							type="button"
							variant="outline"
							size="lg"
							onClick={() => {
								handleOpenChange(false);
							}}
							disabled={isPending}
						>
							Cancel
						</Button>
						<Button type="submit" size="lg" disabled={isPending || trimmed === "" || nameError !== null}>
							{isPending ? "Creating..." : "Create"}
						</Button>
					</DialogFooter>
				</form>
			</DialogContent>
		</Dialog>
	);
}
