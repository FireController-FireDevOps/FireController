// Compares one page's pictures inside the browser, which already has a PNG
// reader and a WebP writer, and returns smaller pictures for the pack.
export const compareVersions = (desk, shots, { scale, size }) => desk.evaluate(compareInPage, { shots, scale, size });

// Standalone: runs in the page. Every later version is compared with the first
// one, row by row, separately above, inside and below <main>. Rows that only
// moved up or down count as the same. Each difference gets a `key` made from its
// own pixels, so the same change on another page has the same key.
export async function compareInPage({ shots, scale, size }) {
  const WINDOW = 16; // rows that must match again before a difference ends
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
  const mix = (hash, value) => Math.imul(hash ^ value, 0x01000193) ^ (hash >>> 15);

  // One number for each row of one part of the picture.
  const readRows = (canvas, [left, top, right, bottom]) => {
    const width = Math.max(1, right - left);
    const height = Math.max(0, bottom - top);
    const rows = new Int32Array(height);
    const pen = canvas.getContext('2d');
    for (let done = 0; done < height; done += 1000) {
      const tall = Math.min(1000, height - done);
      const pixels = new Uint32Array(pen.getImageData(left, top + done, width, tall).data.buffer);
      for (let row = 0; row < tall; row += 1) {
        let hash = 0x811c9dc5 | 0;
        for (let at = row * width; at < (row + 1) * width; at += 1) hash = mix(hash, pixels[at]);
        rows[done + row] = hash;
      }
    }
    return { canvas, left, top, width, rows };
  };
  // A window of one repeated row, such as empty space, matches anywhere, so it
  // never ends a difference.
  const windows = (rows) => {
    const found = [];
    for (let at = 0; at + WINDOW <= rows.length; at += 1) {
      let hash = 0;
      let plain = true;
      for (let next = at; next < at + WINDOW; next += 1) {
        hash = mix(hash, rows[next]);
        if (rows[next] !== rows[at]) plain = false;
      }
      found.push(plain ? undefined : hash);
    }
    return found;
  };
  // Something that moved by part of a pixel is drawn a hair differently. That is
  // no change: every dot is still within the colours just above and below it.
  const NEAR = 2;
  const barelyMoved = (one, other) => {
    const tallOne = one.to - one.from;
    const tallOther = other.to - other.from;
    if (Math.abs(tallOne - tallOther) > NEAR || one.width !== other.width) return false;
    const read = ({ canvas, left, width, from }, height) =>
      canvas.getContext('2d').getImageData(left, from - 2 * NEAR, width, height).data;
    const height = Math.max(tallOne, tallOther) + 4 * NEAR;
    const step = one.width * 4;
    const [a, b] = [read(one, height), read(other, height)];
    const within = (x, y) => {
      for (let at = 2 * NEAR * step; at < (height - 2 * NEAR) * step; at += 1) {
        let low = 255;
        let high = 0;
        for (let near = -NEAR; near <= NEAR; near += 1) {
          const value = y[at + near * step];
          if (value < low) low = value;
          if (value > high) high = value;
        }
        if (x[at] < low - 12 || x[at] > high + 12) return false;
      }
      return true;
    };
    return within(a, b) && within(b, a);
  };
  const differences = (before, after) => {
    const a = before.rows;
    const b = after.rows;
    const out = [];
    let endA = a.length;
    let endB = b.length;
    let i = 0;
    let j = 0;
    while (i < endA && i < endB && a[i] === b[i]) i += 1;
    if (i === endA && i === endB) return out;
    j = i;
    while (endA > i && endB > j && a[endA - 1] === b[endB - 1]) {
      endA -= 1;
      endB -= 1;
    }
    const windowsA = windows(a);
    const places = new Map();
    for (const [at, hash] of windows(b).entries())
      if (hash !== undefined) places.set(hash, [...(places.get(hash) ?? []), at]);
    const found = [];
    while (i < endA || j < endB) {
      let next;
      for (let at = i; at < endA && !next; at += 1) {
        const place = places.get(windowsA[at])?.find((row) => row >= j && row < endB && at + row > i + j);
        if (place !== undefined) next = [at, place];
      }
      const [toA, toB] = next ?? [endA, endB];
      found.push([i, toA, j, toB]);
      [i, j] = [toA, toB];
      while (i < endA && j < endB && a[i] === b[j]) {
        i += 1;
        j += 1;
      }
    }
    // Differences close together, such as the lines of one paragraph, are one change.
    const joined = [];
    for (const [fromA, toA, fromB, toB] of found) {
      const side = (part, from, to) => ({ ...part, from: part.top + from, to: part.top + to });
      if (barelyMoved(side(before, fromA, toA), side(after, fromB, toB))) continue;
      const last = joined.at(-1);
      if (last && fromA - last[1] < 24 * scale) [last[1], last[3]] = [toA, toB];
      else joined.push([fromA, toA, fromB, toB]);
    }
    for (const [fromA, toA, fromB, toB] of joined) {
      let hash = 0;
      for (const [rows, from, to] of [
        [a, fromA, toA],
        [b, fromB, toB],
      ]) {
        hash = mix(hash, to - from);
        for (let row = from; row < to; row += 1) hash = mix(hash, rows[row]);
      }
      out.push({ hash, from: [before.top + fromA, before.top + toA], to: [after.top + fromB, after.top + toB] });
    }
    return out;
  };

  const canvases = [];
  for (const shot of shots) canvases.push(await draw(shot));
  // Above, inside and below <main>, or the whole page when both have no <main>.
  const partsOf = (index) => {
    const { width, height } = canvases[index];
    const { main } = shots[index];
    if (!main) return [[0, 0, width, height]];
    const inside = (value, most) => Math.max(0, Math.min(most, Math.round(value * scale)));
    // Keep the side margins. Cropping each main to its own bounds would
    // hide a shifted column and discard anything drawn beside it.
    const [top, bottom] = [inside(main.top, height), inside(main.bottom, height)];
    return [
      [0, 0, width, top],
      [0, top, width, bottom],
      [0, bottom, width, height],
    ];
  };
  const found = [];
  for (let index = 1; index < shots.length; index += 1) {
    if (shots[index].png === shots[0].png) continue;
    let [before, after] = [partsOf(0), partsOf(index)];
    if (before.length !== after.length) {
      before = [[0, 0, canvases[0].width, canvases[0].height]];
      after = [[0, 0, canvases[index].width, canvases[index].height]];
    }
    for (const [part, box] of before.entries())
      for (const { hash, from, to } of differences(readRows(canvases[0], box), readRows(canvases[index], after[part])))
        found.push({ key: `${index}.${part}.${hash >>> 0}`, index, from, to });
  }

  // Where a row of the first version is in another one.
  const placeIn = (index, row) => {
    let moved = 0;
    for (const { index: other, from, to } of found)
      if (other === index && from[0] < row) moved += to[1] - to[0] - (from[1] - from[0]);
    return row + moved;
  };
  const wide = size === 'phone' ? 390 : 720;
  const tall = size === 'phone' ? 560 : 450;
  const ratio = wide / canvases[0].width;
  const view = Math.round(tall / ratio);
  const preview = async (canvas, start) => {
    const top = Math.max(0, Math.min(start - 60 * scale, canvas.height - view));
    const small = new OffscreenCanvas(wide, Math.max(1, Math.round(Math.min(view, canvas.height) * ratio)));
    const pen = small.getContext('2d');
    pen.imageSmoothingQuality = 'high';
    pen.drawImage(canvas, 0, top, canvas.width, small.height / ratio, 0, 0, wide, small.height);
    return save(small, 0.7);
  };
  // One set of small pictures for each stretch of the page that has differences.
  const starts = [];
  found.sort((one, other) => one.from[0] - other.from[0]);
  for (const difference of found) {
    const row = difference.from[0];
    if (starts.length < 6 && (!starts.length || row > starts.at(-1) + view - 160 * scale)) starts.push(row);
    difference.view = starts.length - 1;
  }
  const views = [];
  for (const start of starts.length ? starts : [0]) {
    const pictures = [];
    for (const [index, canvas] of canvases.entries()) pictures.push(await preview(canvas, placeIn(index, start)));
    views.push(pictures);
  }
  const marks = (index) =>
    found
      .filter((difference) => !index || difference.index === index)
      .map((difference) => (index ? difference.to : difference.from).map((row) => Math.round(row / scale)));
  const out = [];
  for (const [index, canvas] of canvases.entries())
    out.push({
      version: shots[index].version,
      width: canvas.width / scale,
      height: canvas.height / scale,
      cut: shots[index].cut || undefined,
      marks: marks(index),
      full: await save(canvas, 0.75),
    });
  for (const canvas of canvases) canvas.width = canvas.height = 0;
  return { found: found.map(({ key, view: at }) => ({ key, view: at })), views, shots: out };
}
