// A plain list of every page and state in the demo.
import './index-page.css';
import { demoPages } from './pages';

const page = document.getElementById('demo-index')!;
const add = <K extends keyof HTMLElementTagNameMap>(parent: Element, tag: K, text = '') => {
  const node = document.createElement(tag);
  node.textContent = text;
  parent.append(node);
  return node;
};
add(page, 'h1', 'FireController demo');
const home = add(add(page, 'p'), 'a', 'Back to the demo');
home.setAttribute('href', '/');
add(page, 'p', 'Every project, name and number here is made up, and nothing moves. Pick a page to open it.');
for (const { title, note, links } of demoPages()) {
  const section = add(page, 'section');
  add(section, 'h2', title);
  if (note) add(section, 'p', note);
  const list = add(section, 'ul');
  for (const [text, href] of links) add(add(list, 'li'), 'a', text).setAttribute('href', href);
}
