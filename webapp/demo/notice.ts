// The demo's own words on the page: a short notice after something that cannot
// work here, and a line on every page that says the data is made up.
import { projects } from './data/world';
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

export function showStrip() {
  const strip = document.createElement('p');
  strip.id = 'demo-strip';
  const product = document.createElement('a');
  product.href = 'https://firedevops.net/firecontroller';
  product.textContent = 'FireController';
  const intro = document.createElement('span');
  intro.append('This is a demo of ', product, '.');
  const name = document.createTextNode('');
  const showProject = (pathname: string) => {
    const handle = pathname.split('/')[2];
    const sample = projects.find(({ project }) => project.handle === handle || project.id === handle);
    const next = (sample ?? projects[0]).project.name;
    if (name.data !== next) name.data = next;
  };
  showProject(location.pathname);
  strip.append(intro, ' ', name, ' is a made-up project. ');
  const link = document.createElement('a');
  link.href = '/demo.html';
  link.textContent = 'All pages and states';
  strip.append(link);
  document.body.prepend(strip);
  return showProject;
}
