import type { ChannelModel } from '../types';

const PER_MILLION = 1_000_000;

// toPrecision drops the float noise of the multiply (2.5e-8 * 1e6 is
// 0.024999999999999998), and Intl rounds the decimal that is left half up,
// where toFixed would round the binary value (0.285 to 0.28).
function perMillion(perToken: number): number {
  return Number((perToken * PER_MILLION).toPrecision(12));
}

const twoDecimals = new Intl.NumberFormat('en', { minimumFractionDigits: 2, maximumFractionDigits: 2, useGrouping: false });
const threeDecimals = new Intl.NumberFormat('en', { minimumFractionDigits: 3, maximumFractionDigits: 3, useGrouping: false });

function money(n: number): string {
  return '$' + (n === 0 || n >= 0.01 ? twoDecimals : threeDecimals).format(n);
}

/** "$<in> / $<out>" per 1M tokens, or null when nothing prices the model; a price of 0 is a price. */
export function formatModelPrice(m: ChannelModel): string | null {
  if (!m.priced) return null;
  return `${money(perMillion(m.prompt_price_per_tok))} / ${money(perMillion(m.completion_price_per_tok))}`;
}

const contextFormat = new Intl.NumberFormat('en', { notation: 'compact', maximumSignificantDigits: 3 });

/** "1.05M", "262K"; "-" when the gateway publishes no context window (0). */
export function formatContextWindow(tokens: number): string {
  return tokens > 0 ? contextFormat.format(tokens) : '-';
}
