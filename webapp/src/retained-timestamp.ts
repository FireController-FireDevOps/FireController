// Go's RFC3339 parser accepts a one-digit hour and a comma before fractional
// seconds. Normalize a parse copy only; retained evidence keeps its spelling.
export function retainedTimestampForParse(value: string): string {
  return value.replace(
    /^(\d{4}-\d{2}-\d{2}T)(\d{1,2})(:\d{2}:\d{2})([.,]\d+)?(Z|[+-]\d{2}:\d{2})$/u,
    (_, date: string, hour: string, time: string, fraction: string | undefined, zone: string) =>
      date + hour.padStart(2, '0') + time + (fraction?.replace(',', '.') ?? '') + zone,
  );
}

// Persisted Go review timestamps can carry a signed 24-hour zone. Validate the
// original local calendar before applying its offset; never rewrite the record.
export function retainedWideOffset(value: string): { local: string; offset: number } | undefined {
  const zone = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?([+-])24:00$/u.exec(value);
  return zone ? { local: value.slice(0, -6) + 'Z', offset: zone[1] === '+' ? 86400000 : -86400000 } : undefined;
}

export function retainedTimestampMillis(value: string): number {
  const parsed = retainedTimestampForParse(value);
  const wideOffset = retainedWideOffset(parsed);
  return wideOffset ? Date.parse(wideOffset.local) - wideOffset.offset : Date.parse(parsed);
}
