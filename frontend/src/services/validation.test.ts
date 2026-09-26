import assert from 'node:assert/strict';
import { test } from 'node:test';
import { isDashboard, isHistory, restoreDemo } from './validation';
import { resetSyntheticDemo, requestSummary, advanceDemo } from './syntheticDemo';

await test('saved demo requests survive a reload and invalid audit data is rejected', () => {
  resetSyntheticDemo();
  const change = requestSummary(6, 'researcher');
  const saved = advanceDemo();
  assert.deepEqual(restoreDemo(saved), saved);
  assert.equal(restoreDemo({ ...saved, requests: [{ ...change, audit: [null] }] }), undefined);
});
await test('live dashboard accepts the gateway response without browser-only settings', () => {
  const dashboard = {
    link_up: false,
    link_changed_at: '2026-09-26T12:00:00Z',
    pending_revision: '',
    delivered_revision: '',
    requests: [],
    workload: { desired_schedule: '0 */6 * * *' },
    demo_controls_enabled: false,
  };
  assert.ok(isDashboard(dashboard));
  assert.equal(isDashboard({ ...dashboard, link_up: 'false' }), false);
});
await test('station readings accept zero and reject nonnumeric measurements', () => {
  const reading = {
    id: '1',
    source: 'aws',
    station: 'maitri',
    observed_at: '2026-09-26T12:00:00Z',
    ingested_at: '2026-09-26T12:00:01Z',
    values: { temperature_c: 0 },
  };
  assert.ok(isHistory([reading]));
  assert.equal(isHistory([{ ...reading, values: { temperature_c: 'cold' } }]), false);
});
