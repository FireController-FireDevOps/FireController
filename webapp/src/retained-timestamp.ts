// Go's RFC3339 parser accepts a one-digit hour and a comma before fractional
// seconds. Normalize a parse copy only; retained evidence keeps its spelling.
export function retainedTimestampForParse(value: string): string {
  return value.replace(
    /^(\d{4}-\d{2}-\d{2}T)(\d{1,2})(:\d{2}:\d{2})([.,]\d+)?(Z|[+-]\d{2}:\d{2})$/u,
    (_, date: string, hour: string, time: string, fraction: string | undefined, zone: string) =>
      date + hour.padStart(2, '0') + time + (fraction?.replace(',', '.') ?? '') + zone,
  );
}

// Persisted Go review timestamps can carry hour 24 or minute 60 in the zone. Validate the
// original local calendar before applying its offset; never rewrite the record.
export function retainedWideOffset(value: string): { local: string; offset: number } | undefined {
  const zone = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?([+-])(\d{2}):(\d{2})$/u.exec(value);
  if (!zone) return undefined;
  const hours = Number(zone[2]);
  const minutes = Number(zone[3]);
  if (hours > 24 || minutes > 60 || (hours < 24 && minutes < 60)) return undefined;
  return { local: value.slice(0, -6) + 'Z', offset: (zone[1] === '+' ? 1 : -1) * (hours * 60 + minutes) * 60000 };
}

export function retainedTimestampMillis(value: string): number {
  const parsed = retainedTimestampForParse(value);
  const wideOffset = retainedWideOffset(parsed);
  return wideOffset ? Date.parse(wideOffset.local) - wideOffset.offset : Date.parse(parsed);
}
