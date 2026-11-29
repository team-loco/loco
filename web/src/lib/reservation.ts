import { BYTES_PER_MI, formatCpu, formatMemory } from "./quantity";

export function reservationQuantity(value: bigint | number, memory: boolean): string {
	return memory ? `${formatMemory(Number(value) / BYTES_PER_MI)}B` : formatCpu(Number(value));
}
