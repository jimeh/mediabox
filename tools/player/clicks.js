// Finds clicks in sound, as when a player leaves a hole of 1 ms between two segments. It needs
// nothing of the browser, so that it can be tried anywhere.

const ORDER = 24;
const PEAK = 25; // how far above the usual error a click is
const QUIET = 0.001; // nobody hears less than this

// Each sample of a tone, of music or of speech follows from those before it. These are the
// factors for that, by the method of Levinson and Durbin.
function predictor(samples) {
  const shaped = samples.map((s, i) => s * (0.5 - 0.5 * Math.cos((2 * Math.PI * i) / samples.length)));
  const sums = [];
  for (let lag = 0; lag <= ORDER; lag++) {
    let sum = 0;
    for (let i = lag; i < shaped.length; i++) sum += shaped[i] * shaped[i - lag];
    sums.push(sum);
  }
  let error = sums[0] * (1 + 1e-9) + 1e-12;
  let factors = [];
  for (let i = 1; i <= ORDER; i++) {
    let rest = sums[i];
    factors.forEach((f, k) => { rest -= f * sums[i - 1 - k]; });
    const last = rest / error;
    factors = [...factors.map((f, k) => f - last * factors[i - 2 - k]), last];
    error *= 1 - last * last;
  }
  return factors;
}

// Returns where clicks are in the samples of one channel. A click of several samples is there once.
export function findClicks(channel, rate) {
  const samples = Float64Array.from(channel);
  const factors = predictor(samples);
  const errors = samples.map((s, i) => {
    if (i < ORDER) return 0;
    for (let k = 0; k < ORDER; k++) s -= factors[k] * samples[i - 1 - k];
    return Math.abs(s);
  });
  const usual = Float64Array.from(errors).sort()[errors.length >> 1];
  const limit = Math.max(QUIET, PEAK * usual);
  const found = [];
  errors.forEach((error, i) => {
    if (error > limit && !(i - found.at(-1) < rate / 50)) found.push(i);
  });
  return found;
}

// Says if it finds a hole of 1 ms in a tone, and nothing in the same tone without it.
export function finds() {
  const rate = 48000;
  const tone = Float64Array.from({ length: rate }, (_, i) => 0.3 * Math.sin((2 * Math.PI * 130 * i) / rate));
  const holed = tone.map((s, i) => (i >= 24000 && i < 24048 ? 0 : s));
  return !findClicks(tone, rate).length && findClicks(holed, rate).length === 1;
}
