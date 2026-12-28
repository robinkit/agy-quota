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

test('resolvePrice 支持 gemini-4-carbon 3× 权重价精确与前缀匹配及计费', () => {
  for (const model of ['gemini-4-carbon', 'gemini-4-carbon-high', 'gemini-4-carbon-medium', 'gemini-4-carbon-low']) {
    const p = resolvePrice(model);
    assert.equal(p.unconfigured, false);
    assert.equal(p.pool, POOL_GEMINI);
    assert.equal(p.inputPrice, 12.0);
    assert.equal(p.cacheReadPrice, 0.6);
    assert.equal(p.outputPrice, 60.0);
    assert.match(p.note ?? '', /Antigravity 3×/);
    assert.match(p.note ?? '', /-high\/-medium\/-low/);
  }
  const cost = calcCostUSD(1_000_000, 2_000_000, 500_000, resolvePrice('gemini-4-carbon-high'));
  assert.ok(Math.abs(cost - 43.2) < 1e-9, `expected 43.2, got ${cost}`);
});

test('resolvePrice 支持 Antigravity Orchestrator 3 个模型、最长前缀优先级与计费', () => {
  // 1. gemini-pro-orchestrator-neon 必须优先命中自身，绝不可被短前缀 gemini-pro-orchestrator 误命中成 $12/$0.60/$60
  for (const model of ['gemini-pro-orchestrator-neon', 'gemini-pro-orchestrator-neon-high']) {
    const p = resolvePrice(model);
    assert.equal(p.unconfigured, false);
    assert.equal(p.modelPattern, 'gemini-pro-orchestrator-neon');
    assert.equal(p.pool, POOL_GEMINI);
    assert.equal(p.inputPrice, 3.0);
    assert.equal(p.cacheReadPrice, 0.15);
    assert.equal(p.outputPrice, 15.0);
    assert.equal(p.note, 'Orchestrator (Neon) 规划端（底层同 gemini-4-neon）');
    const cost = calcCostUSD(1_000_000, 2_000_000, 500_000, p);
    assert.ok(Math.abs(cost - 10.8) < 1e-9, `model=${model}: expected 10.8, got ${cost}`);
  }

  // 2. gemini-flash-worker-agy
  for (const model of ['gemini-flash-worker-agy', 'gemini-flash-worker-agy-preview']) {
    const p = resolvePrice(model);
    assert.equal(p.unconfigured, false);
    assert.equal(p.modelPattern, 'gemini-flash-worker-agy');
    assert.equal(p.pool, POOL_GEMINI);
    assert.equal(p.inputPrice, 1.5);
    assert.equal(p.cacheReadPrice, 0.075);
    assert.equal(p.outputPrice, 7.5);
    assert.equal(p.note, 'Orchestrator 执行端 Worker（M669，底层同 gemini-4-hydrogen / gemini-helium）');
    const cost = calcCostUSD(1_000_000, 2_000_000, 500_000, p);
    assert.ok(Math.abs(cost - 5.4) < 1e-9, `model=${model}: expected 5.4, got ${cost}`);
  }

  // 3. gemini-pro-orchestrator
  for (const model of ['gemini-pro-orchestrator', 'gemini-pro-orchestrator-high']) {
    const p = resolvePrice(model);
    assert.equal(p.unconfigured, false);
    assert.equal(p.modelPattern, 'gemini-pro-orchestrator');
    assert.equal(p.pool, POOL_GEMINI);
    assert.equal(p.inputPrice, 12.0);
    assert.equal(p.cacheReadPrice, 0.6);
    assert.equal(p.outputPrice, 60.0);
    assert.equal(p.note, 'Orchestrator (Carbon) 规划端，按 Antigravity 3× 权重计价（底层同 gemini-4-carbon）');
    const cost = calcCostUSD(1_000_000, 2_000_000, 500_000, p);
    assert.ok(Math.abs(cost - 43.2) < 1e-9, `model=${model}: expected 43.2, got ${cost}`);
  }
});
