import { findClicks, finds } from "./clicks.js";
import { findGaps } from "./gaps.js";

const $ = (id) => document.getElementById(id);
const [video, tested, state, segment, sounds] = ["video", "tested", "state", "segment", "sound"].map($);
const buttons = $("test").elements;

const BEGIN = 0.01; // seconds, which is behind all pictures that an edit list hides

let films = []; // with a name, and the row of the table
let turns = 0; // so that a film that comes late does not replace a newer one
let now = null; // the film that is played: its number, where its segments start, and its player

function say(text) {
  const line = document.createElement("li");
  line.textContent = text;
  $("messages").append(line);
}

// --- playing ---

// Gives a film to one of the two videos, from segments or as the file is. The result has a promise that
// fails if it cannot be played. A browser may play a file of which there are no segments.
async function load(player, number, sound, original = false) {
  close();
  const turn = ++turns;
  const folder = `films/${number}/${sound}/`;
  const answer = await fetch(`${folder}info.json`);
  const problem = answer.ok ? "" : `No segments: ${(await answer.text()).trim()}`;
  if (problem && !original) throw new Error(problem);
  const info = problem ? { starts: [], sounds: [], sound: -1, notes: [problem] } : await answer.json();
  const film = { number, player, folder, ...info };
  if (turn !== turns) throw new Error("Stopped");
  film.failed = new Promise((_, fail) => {
    film.fail = (text) => {
      film.hls?.destroy();
      say(text);
      fail(new Error(text));
    };
  });
  film.failed.catch(() => {});
  film.notes.forEach(say);
  // A browser can wait forever at the start if the pictures of a film begin later than its sound. Not
  // every browser sends an event when it has them.
  film.looking = setInterval(() => {
    const { buffered } = player;
    if (player.played.length) clearInterval(film.looking);
    else if (buffered.length && player.currentTime < buffered.start(0)) player.currentTime = buffered.start(0) + 0.01;
  }, 200);
  player.onerror = () => film.fail(`Error ${player.error.code}: ${player.error.message}`);
  // If Safari plays from 0, it shows the hidden pictures, very fast. Its own player does not take the start
  // from the playlist.
  if (!original) player.onloadedmetadata = () => { player.currentTime = Math.max(player.currentTime, BEGIN); };
  if (original) {
    player.src = `films/${number}/original`;
  } else if (window.Hls?.isSupported()) {
    film.hls = new Hls();
    film.hls.on(Hls.Events.ERROR, (_, data) => {
      const text = `${data.details} ${data.error?.message ?? ""}`;
      if (data.fatal) film.fail(`Error: ${text}`);
      else say(`Warning: ${text}`);
    });
    film.hls.loadSource(`${folder}film.m3u8`);
    film.hls.attachMedia(player);
  } else if (player.canPlayType("application/vnd.apple.mpegurl")) {
    player.src = `${folder}film.m3u8`;
  } else {
    throw new Error("This browser cannot play it, or hls.js could not be loaded");
  }
  now = film;
  return film;
}

function close() {
  if (!now) return;
  now.hls?.destroy();
  clearInterval(now.looking);
  now.player.onerror = now.player.onloadedmetadata = null;
  now.player.removeAttribute("src");
  now.player.load();
  now = null;
}

const startOf = (film, i) => (film.player.seekable.length ? film.player.seekable.start(0) : 0) + film.starts[i];

function show(number, player) {
  for (const film of films) film.row.removeAttribute("aria-current");
  films[number].row.setAttribute("aria-current", "true");
  $("name").textContent = films[number].name;
  $("messages").replaceChildren();
  state.textContent = "Loading";
  video.hidden = player !== video;
  tested.hidden = player !== tested;
}

async function play(number, sound = "first") {
  show(number, video);
  location.hash = encodeURIComponent(films[number].name);
  try {
    const original = $("original").checked;
    const film = await load(video, number, sound, original);
    sounds.replaceChildren(...film.sounds.map((s) => new Option(s.text, s.stream)), new Option("none", "none"));
    sounds.value = film.sound < 0 ? "none" : film.sound;
    sounds.disabled = original; // the browser chooses
    segment.max = Math.max(1, film.starts.length - 1);
    await video.play().catch(() => {}); // a browser can wait for the user
  } catch (err) {
    if (err.message !== "Stopped") say(err.message);
  }
}

video.addEventListener("waiting", () => say(`${video.currentTime.toFixed(2)} s: waiting for data`));
sounds.addEventListener("change", () => now && play(now.number, sounds.value));
$("original").addEventListener("change", () => play(films.findIndex((film) => film.row.hasAttribute("aria-current")), sounds.value || "first"));
$("jump").addEventListener("submit", (event) => {
  event.preventDefault();
  if (!now?.starts[segment.valueAsNumber]) return;
  video.currentTime = Math.max(startOf(now, 0), startOf(now, segment.valueAsNumber) - 2);
  video.play();
});
setInterval(() => {
  if (!now) return;
  const at = now.starts.findLastIndex((_, i) => startOf(now, i) <= now.player.currentTime);
  const { droppedVideoFrames, totalVideoFrames } = now.player.getVideoPlaybackQuality();
  const place = now.starts.length ? `Segment ${Math.max(at, 0)} of 0 to ${now.starts.length - 1}, ` : "";
  state.textContent = `${place}${droppedVideoFrames} of ${totalVideoFrames} pictures dropped`;
}, 1000);

// --- testing ---

const BEFORE = 1.2; // seconds that are played before a joint, and behind it
const START = 0.4; // of them are not recorded, because a sound that starts is a click too
const BEHIND = 0.5;
const NEAR = 0.15; // how exact the time of a sample is known

let context = null, volume = null;
let blocks = null; // of sound, while it is recorded
let stopped = false;

const wait = (ms) => new Promise((done) => { setTimeout(done, ms); });

// Says what a browser has, for a film that does not play.
function stateOf({ buffered, currentTime, readyState }) {
  const parts = Array.from({ length: buffered.length }, (_, i) => `${buffered.start(i).toFixed(3)} to ${buffered.end(i).toFixed(3)} s`);
  return `It is at ${currentTime.toFixed(3)} s in state ${readyState}, and has ${parts.join(", ") || "nothing"}`;
}

async function until(what, film, seconds, text) {
  for (const end = performance.now() + seconds * 1000; !what();) {
    if (stopped) throw new Error("Stopped");
    if (performance.now() > end) throw new Error(typeof text === "function" ? text() : text);
    await Promise.race([wait(20), film.failed]);
  }
}

// Everything that the second video plays goes through this. A worklet would be newer, but a browser
// only has it on localhost or with HTTPS. Call it from a click, or the browser refuses to play.
function startSound() {
  tested.play().catch(() => {});
  if (!context) {
    context = new AudioContext();
    volume = context.createGain();
    volume.connect(context.destination);
    const tap = context.createScriptProcessor(8192, 2, 1);
    tap.onaudioprocess = (event) => {
      const channels = [0, 1].map((c) => event.inputBuffer.getChannelData(c).slice());
      blocks?.push({ end: tested.currentTime, at: event.playbackTime, channels });
    };
    const source = context.createMediaElementSource(tested);
    source.connect(tap).connect(context.destination);
    source.connect(volume);
  }
  volume.gain.value = $("loud").checked ? 1 : 0;
  return context.resume();
}

// Listens to a joint up to three times, because a busy computer can lose sound and make clicks of its
// own. What counts is there twice. Returns null if the sound could not be recorded.
async function listenWell(film, i) {
  let before = null;
  for (let again = 0; again < 3; again++) {
    const heard = await listen(film, i);
    if (!heard) continue;
    if (before) return { ...heard, near: heard.near && before.near, elsewhere: heard.elsewhere && before.elsewhere };
    if (!heard.near && !heard.elsewhere) return heard;
    before = heard;
  }
  return null;
}

// Records the sound around a joint, and says if it has clicks there.
async function listen(film, i) {
  const joint = startOf(film, i);
  tested.pause();
  tested.currentTime = Math.max(startOf(film, 0), joint - BEFORE);
  await until(() => !tested.seeking && tested.readyState >= 3, film, 15, `It does not get to joint ${i}`);
  await Promise.race([tested.play(), film.failed]);
  const first = tested.currentTime;
  await until(() => tested.currentTime > first + START, film, 5, `It does not play before joint ${i}`);
  blocks = [];
  await until(() => tested.currentTime > joint + BEHIND || tested.ended, film, 8, `It stops at joint ${i}`);
  const heard = blocks;
  blocks = null;
  tested.pause();

  const rate = context.sampleRate, size = 8192;
  // The times are not exact, but a block that is lost makes a whole one of difference.
  const whole = heard.length > 2 && heard.every((b, k) => !k || Math.abs(b.at - heard[k - 1].at - size / rate) < size / rate / 2);
  if (!whole || heard.at(-1).end < joint + NEAR) return null;
  const times = [0, 1].flatMap((c) => findClicks(heard.flatMap((b) => [...b.channels[c]]), rate)).map((n) => {
    const block = heard[Math.floor(n / size)];
    return block.end - (size - (n % size)) / rate - joint;
  });
  return {
    silent: heard.every((b) => b.channels.every((c) => c.every((s) => s === 0))),
    near: times.some((t) => Math.abs(t) < NEAR),
    elsewhere: times.some((t) => Math.abs(t) >= NEAR),
  };
}

// Looks at the segments themselves, whatever the browser makes of them.
async function gapsOf(film, joints) {
  const get = async (name) => {
    const answer = await fetch(film.folder + name);
    if (!answer.ok) throw new Error(`No segment: ${(await answer.text()).trim()}`);
    return answer.arrayBuffer();
  };
  const segments = [];
  for (let i = 0; i < film.starts.length && i <= joints && !stopped; i++) segments.push(await get(`${i}.m4s`));
  return findGaps(await get("header.mp4"), segments);
}

// Returns what is wrong with a film. The gaps count too if the browser cannot play it.
async function check(number, joints) {
  show(number, tested);
  const film = await load(tested, number, "first");
  const gaps = film.sound < 0 ? [] : await gapsOf(film, joints);
  const text = gaps.length && `GAP in the segments: ${gaps.map((g) => `${g.ms.toFixed(2)} ms at ${g.number}`).join(", ")}`;
  try {
    return [text, ...(await playJoints(film, joints))].filter(Boolean).join(". ");
  } catch (err) {
    throw text ? new Error(`${err.message.replace(/\.$/, "")}. ${text}`) : err;
  }
}

// Plays the film around its first joints, and returns what there is to say.
async function playJoints(film, joints) {
  await until(() => tested.readyState >= 2, film, 20, () => `It does not start. ${stateOf(tested)}`);
  const clicks = [], elsewhere = [], unclear = [];
  let silent = 0, count = 0;
  for (let i = 1; i < film.starts.length && count < joints; i++, count++) {
    const heard = await listenWell(film, i);
    if (!heard) {
      unclear.push(i);
      continue;
    }
    silent += heard.silent;
    if (heard.near) clicks.push(i);
    if (heard.elsewhere) elsewhere.push(i);
  }
  const { droppedVideoFrames: dropped } = tested.getVideoPlaybackQuality();
  return [
    !count && "It has only one segment, which plays",
    clicks.length && `CLICK at ${clicks.join(", ")}`,
    elsewhere.length && `Clicks that are not at the joint, and may belong to the film: near ${elsewhere.join(", ")}`,
    film.sound >= 0 && silent && `The browser plays, but gives the page no sound to check: ${silent} of them`,
    unclear.length && `Not recorded well enough: ${unclear.join(", ")}`,
    film.sound < 0 && "No sound",
    ...film.notes,
    dropped > 2 && `${dropped} pictures dropped`,
    count && `${count} joints played`,
  ];
}

async function test(numbers) {
  stopped = false;
  for (const name of ["all", "one"]) buttons[name].disabled = true;
  buttons.stop.disabled = false;
  const ready = startSound();
  try {
    if (!finds()) throw new Error("The search for clicks does not work in this browser");
    await ready;
    for (const [done, number] of numbers.entries()) {
      $("progress").textContent = `Testing film ${done + 1} of ${numbers.length}`;
      const cell = films[number].row.cells[1];
      cell.textContent = "Is tested";
      try {
        cell.textContent = await check(number, $("joints").valueAsNumber);
      } catch (err) {
        const unknown = /bufferAddCodecError|bufferIncompatibleCodecsError/.test(err.message);
        const filmless = /no such stream/.test(err.message);
        const kind = unknown ? "Not for this browser" : filmless ? "Not a film" : "FAILED";
        cell.textContent = stopped ? "" : `${kind}. ${err.message}`;
      }
      if (stopped) break;
    }
    const having = (words) => films.filter((f) => words.test(f.row.cells[1].textContent)).length;
    $("progress").textContent = `${stopped ? "Stopped" : "Done"}. Gaps, clicks or failures in ${having(/GAP|CLICK|FAILED/)} films. ` +
      `Could not listen to ${having(/no sound to check|Not recorded/)} films`;
  } catch (err) {
    $("progress").textContent = err.message;
  }
  if (now?.player === tested) close();
  blocks = null;
  for (const name of ["all", "one"]) buttons[name].disabled = false;
  buttons.stop.disabled = true;
}

$("test").addEventListener("submit", (event) => {
  event.preventDefault();
  const current = films.findIndex((film) => film.row.hasAttribute("aria-current"));
  test(event.submitter?.name === "one" ? [Math.max(0, current)] : [...films.keys()]);
});
buttons.stop.addEventListener("click", () => { stopped = true; });
buttons.copy.addEventListener("click", async () => {
  const text = [navigator.userAgent, ...films.map((f) => `${f.name}: ${f.row.cells[1].textContent || "not tested"}`)].join("\n");
  // Only a page on localhost or with HTTPS may do that, and others show the text.
  try {
    await navigator.clipboard.writeText(text);
    $("progress").textContent = "The results are copied";
  } catch {
    const area = Object.assign(document.createElement("textarea"), { value: text, rows: 10, readOnly: true });
    area.setAttribute("aria-label", "The results, to copy them");
    $("progress").replaceChildren(area);
    area.select();
  }
});

// --- the list ---

for (const [number, name] of (await (await fetch("films.json")).json()).entries()) {
  const row = $("films").insertRow();
  const button = document.createElement("button");
  button.textContent = name;
  button.type = "button";
  button.addEventListener("click", () => {
    stopped = true;
    play(number);
  });
  row.insertCell().append(button);
  row.insertCell();
  films.push({ name, row });
}
const wanted = films.findIndex((film) => film.name === decodeURIComponent(location.hash.slice(1)));
play(Math.max(0, wanted));
