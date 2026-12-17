// Go's RFC3339 parser accepts a one-digit hour and a comma before fractional
// seconds. Normalize a parse copy only; retained evidence keeps its spelling.
export function retainedTimestampForParse(value: string): string {
  return value.replace(
    /^(\d{4}-\d{2}-\d{2}T)(\d{1,2})(:\d{2}:\d{2})([.,]\d+)?(Z|[+-]\d{2}:\d{2})$/u,
    (_, date: string, hour: string, time: string, fraction: string | undefined, zone: string) =>
      date + hour.padStart(2, '0') + time + (fraction?.replace(',', '.') ?? '') + zone,
  );
}
