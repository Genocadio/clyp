import assert from 'node:assert/strict'
import { TransferRateMeter, estimateRemainingSeconds } from './transfer-rate'

// Too little data: no rate yet.
{
  const meter = new TransferRateMeter()
  assert.equal(meter.rate(0), 0)
  meter.push(0, 0)
  meter.push(500, 500)
  assert.equal(meter.rate(500), 0)
}

// Steady 1 MB/s.
{
  const meter = new TransferRateMeter()
  for (let t = 0; t <= 3000; t += 250) meter.push(t * 1000, t)
  assert.equal(meter.rate(3000), 1_000_000)
}

// A resumed transfer starts at a high offset: the offset must not count as speed.
{
  const meter = new TransferRateMeter()
  meter.push(50_000_000, 0)
  meter.push(51_000_000, 1000)
  meter.push(52_000_000, 2000)
  assert.equal(meter.rate(2000), 1_000_000)
}

// Old samples leave the window: the rate follows the recent speed.
{
  const meter = new TransferRateMeter(2000)
  meter.push(0, 0)
  meter.push(10_000_000, 1000) // 10 MB/s burst
  meter.push(10_100_000, 2000)
  meter.push(10_200_000, 3000)
  meter.push(10_300_000, 4000)
  assert.equal(meter.rate(4000), 100_000)
}

// No progress for a while: stalled, so no speed.
{
  const meter = new TransferRateMeter()
  meter.push(0, 0)
  meter.push(1_000_000, 1000)
  meter.push(1_000_000, 2000)
  assert.equal(meter.rate(6000), 0)
}

// A lower total starts over (a retry from an earlier offset).
{
  const meter = new TransferRateMeter()
  meter.push(0, 0)
  meter.push(5_000_000, 1000)
  meter.push(1_000_000, 1100)
  assert.equal(meter.rate(1100), 0)
}

// Coarse progress (one update every 10 s) is not mistaken for a stall.
{
  const meter = new TransferRateMeter(30_000)
  meter.push(0, 0)
  meter.push(16_000_000, 10_000)
  assert.equal(meter.rate(15_000), 1_600_000)
  assert.equal(meter.rate(45_000), 0)
}

assert.equal(estimateRemainingSeconds(10_000, 4_000, 1_000), 6)
assert.equal(estimateRemainingSeconds(10_000, 4_000, 0), null)
assert.equal(estimateRemainingSeconds(10_000, 12_000, 1_000), 0)

console.log('transfer-rate tests passed')
