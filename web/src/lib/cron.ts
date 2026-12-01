import cronstrue from "cronstrue";

import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import type { CronSpec, Resource } from "@gen/loco/resource/v1/resource_pb";

import { getCronSpec } from "@/lib/deployment-utils";
import { resourceConfiguration } from "@/lib/resource-regions";

/** The cron configuration of a resource in an environment. */
export function configuredCron(resource: Resource, environmentId: string): CronSpec | undefined {
	const spec = resourceConfiguration(resource, environmentId)?.spec?.spec;
	return spec?.case === "cron" ? spec.value : undefined;
}

/** A schedule in words on a 24-hour clock; an expression cronstrue cannot read comes back as written. */
export function describeSchedule(schedule: string): string {
	const text = schedule.trim();
	try {
		return cronstrue.toString(text, { use24HourTimeFormat: true });
	} catch {
		return text;
	}
}

/** The IANA zones the browser offers as suggestions; the API decides which it accepts. */
export const TIME_ZONES: readonly string[] = ["UTC", ...Intl.supportedValuesOf("timeZone").filter((z) => z !== "UTC")];

/** A cron job's schedule in words, from the deployment that runs it or else its configuration; empty when neither has one. */
export function cronSchedule(resource: Resource, environmentId: string, deployment: Deployment | undefined): string {
	const schedule =
		(deployment === undefined ? undefined : getCronSpec(deployment)?.schedule) ??
		configuredCron(resource, environmentId)?.schedule;
	return schedule === undefined ? "" : describeSchedule(schedule);
}

/** The note shown whenever a cron job is set to run in more than one region. */
export const MULTI_REGION_NOTE =
	"This job runs once in each region at every scheduled time, so it must be safe to run more than once.";
