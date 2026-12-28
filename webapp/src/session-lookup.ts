import { useEffect, useState } from 'react';

// Start the lookup once per address or explicit retry. The initial null keeps
// the root route (undefined) distinct from an address we have already checked.
export function useSessionLookup(project: string | undefined, retry: number, start: () => void): boolean {
  const [checked, setChecked] = useState<string | undefined | null>(null);
  useEffect(() => {
    setChecked(project);
    start();
  }, [project, retry]);
  return checked === project;
}
