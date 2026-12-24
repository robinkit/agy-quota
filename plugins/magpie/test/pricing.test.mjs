import test from 'node:test';
import assert from 'node:assert/strict';
import { calcCostUSD, POOL_GEMINI, resolvePrice } from '../src/pricing.mjs';

test('resolvePrice 支持 gemini-3.5-flash-lite 精确与前缀匹配及计费', () => {
  for (const model of ['gemini-3.5-flash-lite', 'gemini-3.5-flash-lite-preview']) {
    const p = resolvePrice(model);
    assert.equal(p.unconfigured, false);
    assert.equal(p.pool, POOL_GEMINI);
    assert.equal(p.inputPrice, 0.25);
    assert.equal(p.cacheReadPrice, 0.025);
    assert.equal(p.outputPrice, 1.5);
  }
  const cost = calcCostUSD(1_000_000, 2_000_000, 500_000, resolvePrice('gemini-3.5-flash-lite'));
  assert.ok(Math.abs(cost - 1.05) < 1e-9, `expected 1.05, got ${cost}`);
});
