// Compares one page's pictures inside the browser, which already has a PNG
// reader and a WebP writer, and returns smaller pictures for the pack.
export const compareVersions = (desk, shots, { scale, size }) => desk.evaluate(compareInPage, { shots, scale, size });

// Standalone: runs in the page. Each picture is compared with the first one, from
// the top down and from the bottom up, so content that only moved is not counted
// twice. `change` is "page" when something inside <main> differs, "frame" when
// only the header, menu or edges do.
export async function compareInPage({ shots, scale, size }) {
  const NOISE = 8; // of 255, so a rounding difference in a soft edge is no change
  const draw = async ({ png }) => {
    const bytes = Uint8Array.from(atob(png), (c) => c.charCodeAt(0));
    const bitmap = await createImageBitmap(new Blob([bytes], { type: 'image/png' }));
    const canvas = new OffscreenCanvas(bitmap.width, bitmap.height);
    canvas.getContext('2d', { willReadFrequently: true }).drawImage(bitmap, 0, 0);
    bitmap.close();
    return canvas;
  };
  const save = async (canvas, quality) => {
    const blob = await canvas.convertToBlob({ type: 'image/webp', quality });
    const bytes = new Uint8Array(await blob.arrayBuffer());
    let text = '';
    for (let at = 0; at < bytes.length; at += 32768) text += String.fromCharCode(...bytes.subarray(at, at + 32768));
    return btoa(text);
  };
  const cut = (canvas, box) => {
    const left = box ? Math.max(0, Math.round(box.left * scale)) : 0;
    const top = box ? Math.max(0, Math.round(box.top * scale)) : 0;
    const right = box ? Math.min(canvas.width, Math.round(box.right * scale)) : canvas.width;
    const bottom = box ? Math.min(canvas.height, Math.round(box.bottom * scale)) : canvas.height;
    const width = Math.max(1, right - left);
    const height = Math.max(1, bottom - top);
    return { top, height, width, data: canvas.getContext('2d').getImageData(left, top, width, height).data };
  };
  const sameRow = (a, rowA, b, rowB) => {
    const step = a.width * 4;
    for (let i = 0, x = rowA * step, y = rowB * step; i < step; i += 1)
      if (Math.abs(a.data[x + i] - b.data[y + i]) > NOISE) return false;
    return true;
  };
  // The rows that differ in each picture, or null when none do.
  const differing = (a, b) => {
    if (a.width !== b.width) return { a: [a.top, a.top + a.height], b: [b.top, b.top + b.height] };
    const shorter = Math.min(a.height, b.height);
    let first = 0;
    while (first < shorter && sameRow(a, first, b, first)) first += 1;
    if (first === shorter && a.height === b.height) return null;
    let last = 0;
    while (last < shorter - first && sameRow(a, a.height - 1 - last, b, b.height - 1 - last)) last += 1;
    return { a: [a.top + first, a.top + a.height - last], b: [b.top + first, b.top + b.height - last] };
  };

  const canvases = [];
  for (const shot of shots) canvases.push(await draw(shot));
  let change = 'same';
  const rows = shots.map(() => null);
  const widen = (index, [from, to]) => {
    rows[index] = rows[index] ? [Math.min(rows[index][0], from), Math.max(rows[index][1], to)] : [from, to];
  };
  for (let index = 1; index < shots.length; index += 1) {
    if (shots[index].png === shots[0].png) continue;
    const whole = differing(cut(canvases[0]), cut(canvases[index]));
    if (!whole) continue;
    const both = shots[0].main && shots[index].main;
    const inside = both && differing(cut(canvases[0], shots[0].main), cut(canvases[index], shots[index].main));
    if (inside || !both) change = 'page';
    else if (change === 'same') change = 'frame';
    const found = inside || whole;
    widen(0, found.a);
    widen(index, found.b);
  }

  // The small picture starts just above the first difference.
  const wide = size === 'phone' ? 390 : 720;
  const tall = size === 'phone' ? 560 : 450;
  const out = [];
  for (const [index, canvas] of canvases.entries()) {
    const ratio = wide / canvas.width;
    const view = Math.round(tall / ratio);
    const start = rows[index] ? rows[index][0] - 60 * scale : 0;
    const top = Math.max(0, Math.min(start, canvas.height - view));
    const small = new OffscreenCanvas(wide, Math.round(Math.min(view, canvas.height) * ratio));
    const pen = small.getContext('2d');
    pen.imageSmoothingQuality = 'high';
    pen.drawImage(canvas, 0, top, canvas.width, small.height / ratio, 0, 0, wide, small.height);
    out.push({
      version: shots[index].version,
      width: canvas.width / scale,
      height: canvas.height / scale,
      cut: shots[index].cut || undefined,
      rows: rows[index]?.map((row) => Math.round(row / scale)),
      full: await save(canvas, 0.75),
      preview: await save(small, 0.7),
    });
  }
  return { change, shots: out };
}
