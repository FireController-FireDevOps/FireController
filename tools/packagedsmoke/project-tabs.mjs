// Opens a project tab the way a person does. On a phone some tabs are behind More.
export async function openTab(page, name) {
  const tabs = page.getByRole('navigation', {name:'Project navigation'});
  const link = tabs.getByRole('link', {name, exact:true});
  const all = tabs.getByRole('link', {name, exact:true, includeHidden:true});
  await all.waitFor({state:'attached'});
  if (await link.count() === 0) await tabs.locator('details > summary').click();
  await link.click();
}

// On a phone the tabs are a bar at the bottom of the screen, and the end of the
// page stops above it. Returns whether that holds, and whether More opens and
// closes from the keyboard.
export async function phoneBarWorks(page) {
  const tabs = page.getByRole('navigation', {name:'Project navigation'});
  const more = tabs.locator('details > summary');
  const fits = await page.evaluate(async () => {
    const before = scrollY;
    scrollTo({top:document.documentElement.scrollHeight,behavior:'instant'});
    await new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)));
    const bar = document.querySelector('.phone-tabs').getBoundingClientRect();
    const footer = document.querySelector('.footer').getBoundingClientRect();
    const cells = [...document.querySelectorAll('.phone-tabs > a, .phone-tabs summary')].map(cell => cell.getBoundingClientRect());
    const labels = [...document.querySelectorAll('.phone-tabs > a .tab-label, .phone-tabs summary .tab-label')];
    const ok = Math.abs(bar.bottom - innerHeight) <= 1 && footer.bottom <= bar.top + 1 && cells.length === 5
      && cells.every(cell => cell.height >= 44 && cell.width >= 44 && cell.left >= 0 && cell.right <= innerWidth)
      && labels.every(label => label.scrollWidth <= label.clientWidth + 1);
    scrollTo({top:before,behavior:'instant'});
    return ok;
  });
  await more.focus();
  await page.keyboard.press('Enter');
  const opened = await tabs.getByRole('link', {name:'Settings', exact:true}).isVisible();
  await page.keyboard.press('Escape');
  const closed = await tabs.getByRole('link', {name:'Settings', exact:true}).count() === 0;
  return fits && opened && closed && await more.evaluate(element => element === document.activeElement);
}
