// snrText formats a demod SNR estimate ("27.5 dB"); "no signal" when siglab
// measured none because the symbols read as noise: snr_estimate_db is null
// then (#1496). It used to be the estimator's noise-free maximum, 99 dB.
export function snrText(db: number | null | undefined): string {
  return db == null || !Number.isFinite(db) ? "no signal" : `${db.toFixed(1)} dB`;
}
