import type { ChangeRequest, Dashboard, Observation, DemoState } from './types';
import { statuses } from './types';

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}
const isText = (value: unknown) => typeof value === 'string';
const optionalText = (value: unknown) => value === undefined || isText(value);
const isStatus = (value: unknown) => statuses.some((status) => status === value);
export function isChange(value: unknown): value is ChangeRequest {
  return (
    isRecord(value) &&
    isText(value.request_id) &&
    isStatus(value.status) &&
    [
      value.schedule,
      value.value,
      value.workload_key,
      value.revision,
      value.approved_at,
      value.delivered_at,
      value.reconcile_requested_at,
    ].every(optionalText) &&
    Array.isArray(value.audit) &&
    value.audit.every(
      (event: unknown) =>
        isRecord(event) &&
        isText(event.at) &&
        isStatus(event.status) &&
        isText(event.actor) &&
        optionalText(event.reason) &&
        optionalText(event.revision),
    )
  );
}
export function isDashboard(value: unknown): value is Dashboard {
  return (
    isRecord(value) &&
    typeof value.link_up === 'boolean' &&
    typeof value.demo_controls_enabled === 'boolean' &&
    [value.link_changed_at, value.pending_revision, value.delivered_revision].every(isText) &&
    optionalText(value.applied_revision) &&
    isRecord(value.workload) &&
    isText(value.workload.desired_schedule) &&
    optionalText(value.workload.applied_schedule) &&
    Array.isArray(value.requests) &&
    value.requests.every(isChange) &&
    (value.settings === undefined ||
      (isRecord(value.settings) &&
        Object.values(value.settings).every(
          (s) => isRecord(s) && optionalText(s.applied) && optionalText(s.desired),
        ))) &&
    (value.station_links === undefined ||
      (isRecord(value.station_links) &&
        typeof value.station_links.Maitri === 'boolean' &&
        typeof value.station_links.Bharati === 'boolean'))
  );
}
export function restoreDemo(value: unknown): DemoState | undefined {
  if (
    !isRecord(value) ||
    value.version !== 1 ||
    !isDashboard(value) ||
    !isText(value.applied_revision)
  )
    return;
  const revisions = value.station_revisions ?? {
    Maitri: { delivered: value.delivered_revision, applied: value.applied_revision },
    Bharati: { delivered: '', applied: '' },
  };
  if (!isRecord(revisions)) return;
  const { Maitri, Bharati } = revisions;
  function validPair(pair: unknown): pair is { delivered: string; applied: string } {
    return isRecord(pair) && isText(pair.delivered) && isText(pair.applied);
  }
  if (!validPair(Maitri) || !validPair(Bharati)) return;
  return {
    ...value,
    version: 1,
    applied_revision: value.applied_revision,
    settings: value.settings ?? {},
    station_links: value.station_links ?? { Maitri: value.link_up, Bharati: true },
    station_revisions: { Maitri, Bharati },
  };
}
export function isObservation(value: unknown): value is Observation {
  return (
    isRecord(value) &&
    [value.id, value.station, value.source, value.observed_at, value.ingested_at].every(isText) &&
    isRecord(value.values) &&
    Object.values(value.values).every(Number.isFinite)
  );
}
export function isHistory(value: unknown): value is Observation[] {
  return Array.isArray(value) && value.every(isObservation);
}
