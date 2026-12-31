import type { ComponentProps } from "react";

import { createPopoverHandle, type PopoverTrigger } from "@/components/design/Popover";

/** Opens the details of a map's box or line. */
export type DetailsHandle = NonNullable<ComponentProps<typeof PopoverTrigger>["handle"]>;
export const createDetailsHandle = (): DetailsHandle => createPopoverHandle();
