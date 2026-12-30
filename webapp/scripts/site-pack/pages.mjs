// Which part of the website a page belongs to, and the pages a visitor sees
// without a sign-in.
const AREAS = {
  project: 'Project',
  jobs: 'Jobs',
  changes: 'What changed',
  search: 'Search',
  workers: 'Workers',
  notes: 'Notes',
  inbox: 'Inbox',
  reviews: 'Reviews',
  health: 'Health',
  settings: 'Settings',
};

export function areaOf({ address, signedOut }) {
  if (signedOut || address.startsWith('/public/')) return 'Signed out';
  const [, , , part] = address.split(/[/?]/u);
  return part ? (AREAS[part] ?? 'Other') : 'Delivery';
}

export const signedOutPages = (published) =>
  [
    ['Sign-in', '/projects/lantern'],
    ['Sign-in from a link to a job', '/projects/lantern/jobs'],
    published && ['Published page', published],
    ['Published page that does not exist', '/public/no-such-page'],
    ['Connected apps', '/oauth/apps'],
  ]
    .filter(Boolean)
    .map(([title, address]) => ({ group: 'Without a sign-in', title, address, signedOut: true }));

// Runs in the page before the demo's own script. The demo answers every request
// as a signed-in person, so this refuses all but the public ones.
export function refuseSignIn() {
  let answer = globalThis.fetch;
  Object.defineProperty(globalThis, 'fetch', {
    configurable: true,
    get: () => (input, init) => {
      const { pathname } = new URL(input instanceof Request ? input.url : String(input), location.href);
      if (!pathname.startsWith('/api/') || /^\/api\/v1\/(public|instance)(\/|$)/u.test(pathname))
        return answer(input, init);
      const body = { error: { code: 'unauthorized', message: 'Sign in first.' }, request_id: 'request_demo' };
      return Promise.resolve(
        new Response(JSON.stringify(body), { status: 401, headers: { 'Content-Type': 'application/json' } }),
      );
    },
    set: (next) => {
      answer = next;
    },
  });
}
