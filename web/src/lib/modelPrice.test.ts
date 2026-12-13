import { describe, it, expect } from 'vitest';
import { formatContextWindow, formatModelPrice } from './modelPrice';
import type { ChannelModel } from '../types';

function model(prompt: number, completion: number, priced = true): ChannelModel {
  return { id: 'vendor/model', max_tokens: 200000, prompt_price_per_tok: prompt, completion_price_per_tok: completion, priced };
}

describe('formatModelPrice', () => {
  it.each([
    ['whole dollars', 0.000003, 0.000015, '$3.00 / $15.00'],
    ['cents', 0.00000025, 0.00000125, '$0.25 / $1.25'],
    ['a free model is priced at zero', 0, 0, '$0.00 / $0.00'],
    ['three decimals below a cent', 0.000000003, 0.00000001, '$0.003 / $0.01'],
    ['float noise does not drop a value under the cent boundary', 0.00000001, 0.000000025, '$0.01 / $0.03'],
    ['a half rounds up in decimal', 0.000000285, 0.000000115, '$0.29 / $0.12'],
    ['no grouping on large prices', 0.0012345, 0.002, '$1234.50 / $2000.00'],
  ])('%s', (_name, prompt, completion, want) => {
    expect(formatModelPrice(model(prompt, completion))).toBe(want);
  });

  it('returns null when nothing prices the model, whatever the price fields hold', () => {
    expect(formatModelPrice(model(0, 0, false))).toBeNull();
    expect(formatModelPrice(model(0.000003, 0.000015, false))).toBeNull();
  });
});

describe('formatContextWindow', () => {
  it.each([
    [1048576, '1.05M'],
    [262144, '262K'],
    [1000000, '1M'],
    [200000, '200K'],
    [999, '999'],
    [0, '-'],
  ])('%d gives %s', (tokens, want) => {
    expect(formatContextWindow(tokens)).toBe(want);
  });
});
