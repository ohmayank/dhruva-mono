export type Station = 'maitri' | 'bharti';
export type StationName = 'Maitri' | 'Bharati';
export type Role = 'researcher' | 'approver';
export const statuses = [
  'pending-approval',
  'awaiting-sync',
  'already-generated',
  'delivered',
  'confirmed',
  'failed',
  'rejected',
] as const;
export type Status = (typeof statuses)[number];
export interface ChangeRequest {
  request_id: string;
  status: Status;
  workload_key?: string;
  value?: string;
  schedule?: string;
  revision?: string;
  approved_at?: string;
  delivered_at?: string;
  reconcile_requested_at?: string;
  audit: { status: Status; actor: string; reason?: string; at: string; revision?: string }[];
}
export interface Dashboard {
  link_up: boolean;
  link_changed_at: string;
  pending_revision: string;
  delivered_revision: string;
  applied_revision?: string;
  workload: { desired_schedule: string; applied_schedule?: string };
  requests: ChangeRequest[];
  demo_controls_enabled: boolean;
  settings?: Record<string, { applied?: string; desired?: string }>;
  station_links?: Record<StationName, boolean>;
}
export interface DemoState extends Dashboard {
  version: 1;
  applied_revision: string;
  settings: NonNullable<Dashboard['settings']>;
  station_links: Record<StationName, boolean>;
  station_revisions: Record<StationName, { delivered: string; applied: string }>;
}
export interface Observation {
  id: string;
  station: string;
  source: string;
  observed_at: string;
  ingested_at: string;
  values: Record<string, number>;
}
export interface StationData {
  current: Observation[];
  observations: Observation[];
  status: {
    station: Station;
    latest_observed_at: string;
    latest_ingested_at: string;
    latest_source: string;
    samples_seen: number;
    sources_available: string[];
  };
}
export type WeatherRow = { recorded_at: string; source: string } & Partial<
  Record<MetricKey, number>
>;
export type MetricKey =
  | 'temperature_c'
  | 'relative_humidity_pct'
  | 'air_pressure_hpa'
  | 'wind_speed_mps'
  | 'wind_direction_deg'
  | 'precipitation_rate_mmph';
export interface Dataset {
  table: string;
  station_code: string;
  rows: WeatherRow[];
  columns: { key: keyof WeatherRow; name: string; unit?: string; type?: string }[];
}
