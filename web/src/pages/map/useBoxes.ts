import { create } from "@bufbuild/protobuf";
import { createConnectQueryKey, useMutation, useQuery, useTransport } from "@connectrpc/connect-query";
import {
	clearServiceMapPositions,
	listServiceMapBoxes,
	saveServiceMapBoxes,
} from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import {
	ListServiceMapBoxesResponseSchema,
	SaveServiceMapBoxesRequestSchema,
} from "@gen/loco/environment/v1/environment_pb";
import { useQueryClient } from "@tanstack/react-query";

import { useHeldError } from "@/hooks/useHeldError";
import { toastConnectError } from "@/lib/error-handler";

import { NO_BOXES, readBoxes, withSent, withoutPositions, type Boxes, type Sent } from "./boxes";

const POLL_MS = 60_000;

const request = (boxes: Boxes) => [...boxes].map(([resourceId, box]) => ({ resourceId, ...box }));

/** The boxes people arranged in an environment; undefined until they are read. A failed read leaves none. */
export function useBoxes(environmentId: string) {
	const { data, error, isFetching, errorUpdateCount, refetch } = useQuery(
		listServiceMapBoxes,
		{ environmentId },
		{ refetchInterval: POLL_MS },
	);
	const held = useHeldError(error, isFetching);
	const failed = data === undefined && errorUpdateCount > 0;
	const read = data === undefined ? undefined : readBoxes(data.boxes);
	return { saved: read ?? (failed ? NO_BOXES : undefined), error: failed ? held : null, refetch };
}

/** Saves and clears an environment's boxes, showing the result before the next read. */
export function useSaveBoxes(environmentId: string) {
	const queryClient = useQueryClient();
	const transport = useTransport();
	const queryKey = createConnectQueryKey({
		schema: listServiceMapBoxes,
		transport,
		input: { environmentId },
		cardinality: "finite",
	});
	const show = async (change: (boxes: Boxes) => Boxes) => {
		// A read that started before the save would put the old boxes back.
		await queryClient.cancelQueries({ queryKey });
		queryClient.setQueryData(queryKey, (current) =>
			create(ListServiceMapBoxesResponseSchema, { boxes: request(change(readBoxes(current?.boxes ?? []))) }),
		);
		void queryClient.invalidateQueries({ queryKey });
	};
	const save = useMutation(saveServiceMapBoxes, {
		onSuccess: async (_, variables) => {
			const { boxes: sent, unplacedIds } = create(SaveServiceMapBoxesRequestSchema, variables);
			await show((boxes) => withSent(boxes, { boxes: readBoxes(sent), unplaced: unplacedIds }));
		},
		onError: (error) => {
			toastConnectError(error, "Could not save the layout");
		},
	});
	const clear = useMutation(clearServiceMapPositions, {
		onSuccess: async () => {
			await show(withoutPositions);
		},
		onError: (error) => {
			toastConnectError(error, "Could not go back to the automatic layout");
		},
	});
	return {
		save: ({ boxes, unplaced }: Sent, onSaved: () => void) => {
			save.mutate({ environmentId, boxes: request(boxes), unplacedIds: [...unplaced] }, { onSuccess: onSaved });
		},
		saving: save.isPending,
		clear: (onCleared: () => void) => {
			clear.mutate({ environmentId }, { onSuccess: onCleared });
		},
		clearing: clear.isPending,
	};
}
