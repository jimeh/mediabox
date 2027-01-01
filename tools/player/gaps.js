// Says where the sound of one segment does not end at the time at which that of the next one starts.
// This needs nothing but the bytes, so it also works where a browser does not give its sound away.

function* boxes(view, from = 0, to = view.byteLength) {
  while (from + 8 <= to) {
    const size = view.getUint32(from);
    if (size < 8 || from + size > to) throw new Error("a segment has a box that is not valid");
    const kind = String.fromCharCode(...new Uint8Array(view.buffer, view.byteOffset + from + 4, 4));
    yield { kind, body: new DataView(view.buffer, view.byteOffset + from + 8, size - 8) };
    from += size;
  }
}

function inside(view, ...path) {
  if (!path.length) return [view];
  return [...boxes(view)].filter((b) => b.kind === path[0]).flatMap((b) => inside(b.body, ...path.slice(1)));
}

// The numbers of the tracks with sound, and their units for a second.
export function soundTracks(header) {
  const tracks = new Map();
  for (const track of inside(new DataView(header), "moov", "trak")) {
    const [about] = inside(track, "tkhd"), [media] = inside(track, "mdia", "mdhd"), [handler] = inside(track, "mdia", "hdlr");
    const place = (box) => (box.getUint8(0) === 1 ? 20 : 12); // behind two times
    if (handler.getUint32(8) === 0x736f756e) tracks.set(about.getUint32(place(about)), media.getUint32(place(media)));
  }
  return tracks;
}

// Where the sound of each track starts and ends, for each fragment of a segment.
function spans(segment) {
  return inside(new DataView(segment), "moof", "traf").map((track) => {
    const [head] = inside(track, "tfhd"), [time] = inside(track, "tfdt");
    const flags = head.getUint32(0) & 0xffffff;
    let at = 8 + (flags & 1 ? 8 : 0) + (flags & 2 ? 4 : 0);
    const usual = flags & 8 ? head.getUint32(at) : 0;
    const start = time.getUint8(0) === 1 ? Number(time.getBigUint64(4)) : time.getUint32(4);
    let end = start;
    for (const run of inside(track, "trun")) {
      const has = run.getUint32(0) & 0xffffff;
      at = 8 + (has & 1 ? 4 : 0) + (has & 4 ? 4 : 0);
      const size = [0x100, 0x200, 0x400, 0x800].filter((bit) => has & bit).length * 4;
      for (let i = run.getUint32(4); i > 0; i--, at += size) end += has & 0x100 ? run.getUint32(at) : usual;
    }
    return { track: head.getUint32(4), start, end };
  });
}

// Takes the segments in their order. The result has the number of the segment behind each gap, and
// its length in milliseconds, which is below 0 if the sound overlaps.
export function findGaps(header, segments) {
  const tracks = soundTracks(header), ends = new Map(), found = [];
  segments.forEach((segment, number) => {
    const begun = new Set(); // a gap between two fragments of one segment belongs to the film
    for (const { track, start, end } of spans(segment)) {
      if (!tracks.has(track)) continue;
      const step = begun.has(track) ? 0 : start - (ends.get(track) ?? start);
      begun.add(track);
      if (step) found.push({ number, ms: (step * 1000) / tracks.get(track) });
      ends.set(track, end);
    }
  });
  return found;
}
