// The demo's own words on the page: a short notice after something that cannot
// work here, and on the public copy a line that says the data is made up.
import './notice.css';

let timer: ReturnType<typeof setTimeout> | undefined;
export function showNotice(text: string): void {
  const id = 'demo-notice';
  const notice = document.getElementById(id) ?? document.createElement('div');
  notice.id = id;
  notice.setAttribute('role', 'status');
  notice.textContent = text;
  document.body.append(notice);
  clearTimeout(timer);
  timer = setTimeout(() => notice.remove(), 5000);
}

export function showPublicStrip(): void {
  const strip = document.createElement('p');
  strip.id = 'demo-strip';
  strip.append('This is a demo with made-up data. ');
  const link = document.createElement('a');
  link.href = '/demo.html';
  link.textContent = 'See every page and state';
  strip.append(link);
  document.body.prepend(strip);
}
