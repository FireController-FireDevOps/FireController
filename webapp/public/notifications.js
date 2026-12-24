// Does nothing by itself. A site can only read and clear the notifications it has
// shown when it has a background script, so src/phone-notifications.tsx registers
// this one. Keep it empty: without a fetch handler it can never serve an old
// version of the website, and without a push handler the phone shows
// notifications by itself, as it does when this file is missing.
