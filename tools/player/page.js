import { findClicks, finds } from "./clicks.js";
import { findGaps } from "./gaps.js";

const $ = (id) => document.getElementById(id);
const [video, tested, state, segment] = ["video", "tested", "state", "segment"].map($);
const [mode, engine, sounds] = ["mode", "engine", "sound"].map($); // the three menus
const buttons = $("test").elements;

const BEGIN = 0.01; // seconds, which is behind all pictures that an edit list hides

let films = []; // with a name, and the row of the table
let turns = 0; // so that a film that comes late does not replace a newer one
let now = null; // the film that is played: its number, where its segments start, its sound and its player
let place = {}; // where the film was when it was last seen, to go on there when it is loaded again
let testing = false;

function say(text) {
  const line = document.createElement("li");
  line.textContent = text;
  $("messages").append(line);
}

// --- playing ---

// The player that there is no choice of is not in the menu.
if (!window.Hls?.isSupported()) engine.querySelector("[value='hls.js']").remove();
if (!video.canPlayType("application/vnd.apple.mpegurl")) engine.querySelector("[value=own]").remove();

// Nobody can choose a sound of the file itself, because the browser does.
function lockMenus() {
  const whole = mode.value === "file";
  mode.disabled = testing;
  engine.disabled = testing || whole || engine.length < 2;
  sounds.disabled = testing || whole;
}

// Says if the chosen player knows a sound by the name that the playlist gives it. One without a name is tried.
function plays({ codec }) {
  const type = `audio/mp4; codecs="${codec}"`;
  return !codec || (engine.value === "hls.js" ? Hls.getMediaSource().isTypeSupported(type) : video.canPlayType(type));
}

// Where the segments with the sound of a film are, or those of the picture if it has none.
const folderOf = ({ folder, sound }) => `${folder}${sound ? `${mode.value === "both" ? "both" : "sound"}-${sound.stream}` : "picture"}/`;

// Gives a film to one of the two videos, as the menus say, and goes to a time. The sound is the number of a
// stream or "none". Without a known one, it is the first. The result has a promise that fails if the film
// cannot be played. A browser may play a file of which there are no segments.
async function load(player, number, sound, at = 0) {
  close();
  const turn = ++turns;
  const whole = mode.value === "file", folder = `films/${number}/`;
  const answer = await fetch(`${folder}info.json`);
  const problem = answer.ok ? "" : `No segments: ${(await answer.text()).trim()}`;
  if (problem && !whole) throw new Error(problem);
  const info = problem ? { starts: [], sounds: [], notes: [problem] } : await answer.json();
  if (turn !== turns) throw new Error("Stopped");
  const film = { number, player, folder, ...info };
  if (mode.value === "apart") {
    // A player can refuse a whole playlist for a codec that it does not know.
    film.sounds = info.sounds.filter(plays);
    for (const s of info.sounds) if (!film.sounds.includes(s)) film.notes.push(`Sound ${s.name} is left out, because this player does not know ${s.codec}`);
  }
  film.sound = sound === "none" ? null : film.sounds.find((s) => String(s.stream) === sound) ?? film.sounds[0] ?? null;
  film.failed = new Promise((_, fail) => {
    film.fail = (text) => {
      film.hls?.destroy();
      say(text);
      fail(new Error(text));
    };
  });
  film.failed.catch(() => {});
  film.notes.forEach(say);
  sounds.replaceChildren(...(whole ? [new Option("The browser chooses", "")]
    : [...film.sounds.map((s) => new Option(s.name, s.stream)), new Option("none", "none")]));
  if (!whole) sounds.value = film.sound?.stream ?? "none";
  lockMenus();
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
  const from = Math.max(at, whole ? 0 : BEGIN), wanted = film.sound;
  player.onloadedmetadata = () => {
    if (player.currentTime < from) player.currentTime = from;
    if (film.list && !film.hls) change(film, wanted); // Safari can prefer another one for its language
  };
  film.list = mode.value === "apart" && film.sound !== null; // of all sounds
  const numbers = [film.sound, ...film.sounds.filter((s) => s !== film.sound)].map((s) => s?.stream); // the first is the default
  const url = film.list ? `${folder}film.m3u8?sounds=${numbers}` : `${folderOf(film)}list.m3u8`;
  if (whole) {
    player.src = `${folder}original`;
  } else if (engine.value === "hls.js") {
    film.hls = new Hls({ startPosition: at || -1 });
    watch(film);
    film.hls.loadSource(url);
    film.hls.attachMedia(player);
  } else if (engine.value === "own") {
    player.src = url;
    const list = film.list && player.audioTracks;
    if (list) list.onchange = list.onaddtrack = () => changed(film, Array.from(list).find((track) => track.enabled)?.label);
  } else {
    throw new Error("This browser cannot play it, or hls.js could not be loaded");
  }
  now = film;
  return film;
}

function close() {
  if (!now) return;
  const { player } = now;
  now.hls?.destroy();
  clearInterval(now.looking);
  player.onerror = player.onloadedmetadata = null;
  if (player.audioTracks) player.audioTracks.onchange = player.audioTracks.onaddtrack = null;
  player.removeAttribute("src");
  player.load();
  now = null;
}

function watch(film) {
  const { hls } = film, { Events } = Hls;
  hls.on(Events.ERROR, (_, data) => {
    const text = `${data.details} ${data.error?.message ?? ""}`;
    if (data.fatal) film.fail(`Error: ${text}`);
    else say(`Warning: ${text}`);
  });
  hls.on(Events.AUDIO_TRACK_SWITCHED, (_, track) => changed(film, track.name));
}

// Changes only the sound, and returns false if the player cannot do that.
function change(film, sound) {
  const { hls, player } = film;
  if (hls) {
    const i = hls.audioTracks.findIndex((track) => track.name === sound.name);
    if (i >= 0) hls.audioTrack = i;
    return i >= 0;
  }
  const tracks = Array.from(player.audioTracks ?? []);
  const wanted = tracks.find((track) => track.label === sound.name);
  if (!wanted) return false;
  wanted.enabled = true;
  for (const track of tracks) if (track !== wanted && track.enabled) track.enabled = false;
  return true;
}

// Shows what the player says that it plays, also if somebody chose it in the player's own menu.
function changed(film, name) {
  const sound = film.sounds.find((s) => s.name === name);
  if (film !== now || !sound) return;
  film.sound = sound;
  sounds.value = sound.stream;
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

async function play(number, { sound, at = 0, paused = false } = {}) {
  place = { number, sound, at, paused };
  show(number, video);
  location.hash = encodeURIComponent(films[number].name);
  try {
    const film = await load(video, number, sound, at);
    segment.max = Math.max(1, film.starts.length - 1);
    if (!paused) await video.play().catch(() => {}); // a browser can wait for the user
  } catch (err) {
    if (err.message !== "Stopped") say(err.message);
  }
}

const current = () => films.findIndex((film) => film.row.hasAttribute("aria-current"));

// Loads the film again as the menus now say, and goes on at the same place.
function again() {
  const number = current();
  if (video.readyState) place = { ...place, at: video.currentTime, paused: video.paused }; // otherwise it is still on its way there
  play(number, { ...(place.number === number && place), sound: sounds.value || place.sound });
}

video.addEventListener("waiting", () => say(`${video.currentTime.toFixed(2)} s: waiting for data`));
mode.addEventListener("change", again);
engine.addEventListener("change", again);
sounds.addEventListener("change", () => {
  const sound = now?.sounds.find((s) => String(s.stream) === sounds.value);
  if (!sound || !now.list || !change(now, sound)) again();
});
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
  const where = now.starts.length ? `Segment ${Math.max(at, 0)} of 0 to ${now.starts.length - 1}, ` : "";
  state.textContent = `${where}${droppedVideoFrames} of ${totalVideoFrames} pictures dropped`;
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
  const folder = folderOf(film); // also if the player changes the sound meanwhile
  const get = async (name) => {
    const answer = await fetch(folder + name);
    if (!answer.ok) throw new Error(`No segment: ${(await answer.text()).trim()}`);
    return answer.arrayBuffer();
  };
  const segments = [];
  for (let i = 0; i < film.starts.length && i <= joints && !stopped; i++) segments.push(await get(`${i}.m4s`));
  return findGaps(await get("header.mp4"), segments);
}

// Returns what is wrong with a film. The gaps count too if the browser cannot play it.
async function check(number, joints, sound) {
  show(number, tested);
  const film = await load(tested, number, sound), wanted = film.sound;
  const gaps = film.sound && mode.value !== "file" ? await gapsOf(film, joints) : [];
  const text = gaps.length && `GAP in the segments of sound ${wanted.stream}: ${gaps.map((g) => `${g.ms.toFixed(2)} ms at ${g.number}`).join(", ")}`;
  try {
    const heard = await playJoints(film, joints);
    const other = film.sound !== wanted && `The player chose sound ${film.sound.stream} instead of ${wanted.stream}`;
    return [text, other, ...heard].filter(Boolean).join(". ");
  } catch (err) {
    throw text ? new Error(`${err.message.replace(/\.$/, "")}. ${text}`) : err;
  }
}

// Says what was tested, for the results.
function chosen() {
  const whole = mode.value === "file";
  const parts = [mode, !whole && engine].filter(Boolean).map((menu) => menu.selectedOptions[0]?.text);
  return [...parts, !whole && now?.sound && `sound ${now.sound.stream}`].filter(Boolean).join(", ");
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
  const whole = mode.value === "file";
  return [
    !count && (film.starts.length ? "It has only one segment, which plays" : "It plays"),
    clicks.length && `CLICK at ${clicks.join(", ")}`,
    elsewhere.length && `Clicks that are not at the joint, and may belong to the film: near ${elsewhere.join(", ")}`,
    (film.sound || whole) && silent && `The browser plays, but gives the page no sound to check: ${silent} of them`,
    unclear.length && `Not recorded well enough: ${unclear.join(", ")}`,
    !film.sound && !whole && "No sound",
    ...film.notes,
    dropped > 2 && `${dropped} pictures dropped`,
    count && `${count} joints played`,
  ];
}

async function test(numbers, sound) {
  stopped = false;
  testing = true;
  lockMenus();
  for (const name of ["all", "one"]) buttons[name].disabled = true;
  buttons.stop.disabled = false;
  const ready = startSound();
  try {
    if (!finds()) throw new Error("The search for clicks does not work in this browser");
    // Without a device for sound, a browser can wait for one forever.
    await Promise.race([ready, wait(5000).then(() => { throw new Error("The browser does not start its sound, so there is nothing to listen to"); })]);
    for (const [done, number] of numbers.entries()) {
      $("progress").textContent = `Testing film ${done + 1} of ${numbers.length}`;
      const cell = films[number].row.cells[1];
      cell.textContent = "Is tested";
      try {
        const result = await check(number, $("joints").valueAsNumber, sound);
        cell.textContent = `${result}. ${chosen()}`;
      } catch (err) {
        const unknown = /bufferAddCodecError|bufferIncompatibleCodecsError|manifestIncompatibleCodecsError/.test(err.message);
        const filmless = /no such stream/.test(err.message);
        const kind = unknown ? "Not for this browser" : filmless ? "Not a film" : "FAILED";
        cell.textContent = stopped ? "" : `${kind}. ${err.message}. ${chosen()}`;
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
  testing = false;
  lockMenus();
  for (const name of ["all", "one"]) buttons[name].disabled = false;
  buttons.stop.disabled = true;
}

$("test").addEventListener("submit", (event) => {
  event.preventDefault();
  if (event.submitter?.name === "one") test([Math.max(0, current())], sounds.value);
  else test([...films.keys()]);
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
