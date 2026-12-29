/**
 * An iPhone lets the page stretch past its top and fills the gap with the
 * document's background, which leaves a pale strip between the header and the
 * clock. Near the top the document takes the header's colour instead.
 *
 * The same colour fills a stretch past the bottom, so it only applies while the
 * end of the page is well out of reach. A short page keeps its own colour.
 */
export function headerFillsTop(scrollY: number, screenHeight: number, pageHeight: number): boolean {
  return pageHeight >= screenHeight * 2 && scrollY < screenHeight / 2;
}

export function watchHeaderEdge(root: HTMLElement, content: Element): void {
  const update = () =>
    root.classList.toggle('header-edge', headerFillsTop(window.scrollY, window.innerHeight, root.scrollHeight));
  window.addEventListener('scroll', update, { passive: true });
  window.addEventListener('resize', update);
  new ResizeObserver(update).observe(content);
  update();
}
