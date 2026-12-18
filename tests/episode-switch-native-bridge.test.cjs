// Regression tests for the second-episode switch on the Media3 native path.
//
// The reported symptom (Android TV, hardware HEVC decode priority):
//   episode 1 plays, episode 2 resolves a source ("source ready 6043ms")
//   but the native player never issues a media request
//   (readyState 0 / networkState 0, "no media request record")
//   and the page shows "preparation failed" with the retry button.
//
// These tests drive the real proxy through the same entry points app.js uses
// (video.src = path, video.load(), video.play()) and observe the native
// bridge, so the hand-off between the page and the player stays verifiable.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const source = fs.readFileSync(require.resolve('../core/cmd/hongguotv/ui/native-player.js'), 'utf8');

function fixture(options = {}) {
  const listeners = {};
  const clock = {time: 10000, sequence: 0, jobs: []};
  clock.now = () => clock.time;
  clock.setTimeout = (callback, delay) => {
    const id = ++clock.sequence;
    clock.jobs.push({id, at: clock.time + Math.max(0, Number(delay) || 0), callback});
    return id;
  };
  clock.clearTimeout = id => { clock.jobs = clock.jobs.filter(job => job.id !== id); };
  clock.advance = duration => {
    const target = clock.time + duration;
    let turns = 0, next;
    while ((next = clock.jobs.filter(job => job.at <= target).sort((a, b) => a.at - b.at || a.id - b.id)[0])) {
      if (++turns > 1000) throw new Error('fake timer runaway');
      clock.jobs = clock.jobs.filter(job => job.id !== next.id);
      clock.time = next.at;
      next.callback();
    }
    clock.time = target;
  };

  const domVideo = {
    src: '', currentSrc: '', currentTime: 0, duration: 0, paused: true, ended: false,
    playbackRate: 1, volume: 1, muted: true, readyState: 0, videoWidth: 0, videoHeight: 0,
    classList: {toggle() {}, contains() { return false; }},
    addEventListener(name, listener) { (listeners[name] ||= []).push(listener); },
    getAttribute() { return null; },
    setAttribute() {},
    removeAttribute(name) { if (name === 'src') { this.src = ''; this.currentSrc = ''; } },
    load() { this.readyState = 0; this.currentTime = 0; },
    requestVideoFrameCallback() {},
    play() { this.paused = false; return Promise.resolve(); },
    pause() { this.paused = true; }
  };

  // Every native bridge call is recorded in order. The native side reports
  // its state back through HongguoNativePlayback.event(), which the fixture
  // replays with the session id the page used for play().
  const calls = [];
  const bridge = {
    isAvailable() { return true; },
    engine() { return 'webview_media3'; },
    hardwareHevcPreferred() { return options.hardwareHevc === true; },
    primaryPlayback() { return true; },
    supportsPlaybackMode() { return true; },
    playbackMode() { return 'media3'; },
    setPlaybackMode() {},
    diagnostics() { return '{}'; },
    bounds(l, t, w, h) { calls.push({name: 'bounds', args: [l, t, w, h]}); },
    begin(id) { calls.push({name: 'begin', id}); },
    beginPreservingPlayer(id) { calls.push({name: 'beginPreservingPlayer', id}); },
    supportsEpisodeQueue() { return false; },
    queueNext() {},
    cancelQueuedNext() {},
    play(id, payload) {
      const data = JSON.parse(payload);
      calls.push({name: 'play', id, source: data.source, paused: data.paused});
    },
    resume() { calls.push({name: 'resume'}); },
    pause() { calls.push({name: 'pause'}); },
    stop() { calls.push({name: 'stop'}); },
    setVolume() {},
    setSpeed() {},
    seekTo() {}
  };

  const window = {
    HongguoNativePlayer: bridge,
    addEventListener() {},
    location: {origin: options.origin || 'http://127.0.0.1:37221'},
    localStorage: {getItem() { return null; }, setItem() {}, removeItem() {}}
  };

  const context = vm.createContext({
    document: {
      documentElement: {classList: {add() {}, remove() {}, contains() { return false; }}},
      getElementById(id) { return id === 'hero-video' ? domVideo : null; },
      querySelector() { return {getBoundingClientRect() { return {left: 0, top: 0, width: 1280, height: 720}; }}; }
    },
    window,
    navigator: {userAgent: 'Mozilla/5.0 Chrome/66.0.3359.158'},
    isFinite,
    setTimeout: clock.setTimeout,
    clearTimeout: clock.clearTimeout,
    Date: {now: clock.now},
    Promise, Number, Object, Math, Date, AbortController,
    console
  });
  vm.runInContext(source, context, {filename: 'native-player.js'});

  // app.js reaches the player through document.getElementById('hero-video'),
  // which native-player.js redirects to the native proxy.
  const video = context.document.getElementById('hero-video');
  const native = context.window.HongguoNativePlayback;

  // Replay a native event, the way PlayerBridge does through
  // web.evaluateJavascript("window.HongguoNativePlayback.event(id,name,detail)").
  const emit = (id, name, detail) => native.event(id, name, detail || {});

  return {calls, context, video, emit, clock};
}

const EP1 = '/minireel-proxy/media/aaaaaaaaaaaaaaaaaaaaaaaa.mp4';
const EP2 = '/minireel-proxy/media/bbbbbbbbbbbbbbbbbbbbbbbb.mp4';

// MediaUrlPolicy.valid() as implemented in android/.../MediaUrlPolicy.java.
function mediaUrlPolicyValid(url) {
  try {
    const parsed = new URL(url);
    // URI.getScheme() has no colon, URL.protocol does.
    if (!/^https?$/i.test(parsed.protocol.replace(/:$/, ''))) return false;
    if (parsed.username || parsed.search || parsed.hash) return false;
    const host = parsed.hostname.toLowerCase();
    if (!['127.0.0.1', 'localhost', '[::1]', '::1'].includes(host)) return false;
    return /^\/minireel-proxy\/media\/[a-f0-9]{24}\.mp4$/.test(parsed.pathname);
  } catch (ignored) {
    return false;
  }
}

test('episode 1 and episode 2 each reach the native play() call', async () => {
  const {calls, video} = fixture();

  video.src = EP1;
  video.load();
  await video.play();

  const firstPlays = calls.filter(call => call.name === 'play');
  assert.equal(firstPlays.length, 1, 'episode 1 must reach native play()');
  assert.ok(mediaUrlPolicyValid(firstPlays[0].source), 'episode 1 source must pass MediaUrlPolicy');

  // The page switches to the next episode the same way it does for the first
  // one: assign the new source, load it, then start playback.
  calls.length = 0;
  video.src = EP2;
  video.load();
  await video.play();

  const secondPlays = calls.filter(call => call.name === 'play');
  assert.equal(secondPlays.length, 1, 'episode 2 must reach native play()');
  assert.ok(mediaUrlPolicyValid(secondPlays[0].source), 'episode 2 source must pass MediaUrlPolicy');
});

test('a lost native hand-off is retried with the same source', async () => {
  const {calls, video, clock} = fixture();

  video.src = EP2;
  video.load();
  await video.play();

  // The native player never confirmed the hand-off: no "buffering" event
  // arrived, so the page still has no media request.
  assert.equal(calls.filter(call => call.name === 'play').length, 1);

  clock.advance(5000);

  const plays = calls.filter(call => call.name === 'play');
  assert.equal(plays.length, 2, 'the lost hand-off must be retried once');
  assert.equal(plays[1].source, plays[0].source, 'the retry must reuse the same source');
  assert.equal(plays[1].id, plays[0].id, 'the retry must reuse the same load id');
});

test('a confirmed native hand-off is not retried', async () => {
  const {calls, video, clock, emit} = fixture();

  video.src = EP2;
  video.load();
  await video.play();

  const started = calls.filter(call => call.name === 'play')[0];
  emit(started.id, 'buffering', {});

  clock.advance(5000);

  assert.equal(calls.filter(call => call.name === 'play').length, 1,
    'a confirmed hand-off must not be retried');
});

test('the native error reaches the page with the id the player was started with', async () => {
  const {calls, video, emit} = fixture({hardwareHevc: true});

  video.src = EP2;
  video.load();
  await video.play();

  const started = calls.filter(call => call.name === 'play')[0];
  const errors = [];
  video.addEventListener('error', event => errors.push(event));

  // The native bridge reports the failure with the session id it was
  // started with. The page must receive it, otherwise the real reason stays
  // invisible in the playback diagnostics.
  emit(started.id, 'error', {kind: 'display'});

  assert.equal(errors.length, 1, 'the native error must reach the page');
  assert.equal(video.error && video.error.code, 3, 'the page must expose the media error');
});

test('native events after a failure still reach the page', async () => {
  const {calls, video, emit} = fixture({hardwareHevc: true});

  video.src = EP2;
  video.load();
  await video.play();

  const started = calls.filter(call => call.name === 'play')[0];
  const errors = [];
  video.addEventListener('error', event => errors.push(event));

  emit(started.id, 'error', {kind: 'display'});
  // A second failure of the same session must still be reported. Rolling the
  // load id forward on the first failure silently dropped every later
  // native event, which is why the diagnostics only ever showed a generic
  // "preparation failed" without the real reason.
  emit(started.id, 'error', {kind: 'decoder'});

  assert.equal(errors.length, 2,
    'later native events must still reach the page, got ' + errors.length);
});

test('the native player is asked to start only after every release', async () => {
  const {calls, video} = fixture();

  video.src = EP1;
  video.load();
  await video.play();

  calls.length = 0;
  video.src = EP2;
  video.load();
  await video.play();

  // The native bridge releases the player on every source change and starts
  // the new session with play(). If play() ever ran before the last
  // release, the native side would drop the new session and the episode
  // would stay at readyState 0 with no media request.
  const lastRelease = calls.reduce((last, call, index) =>
    (call.name === 'begin' || call.name === 'beginPreservingPlayer') ? index : last, -1);
  const firstPlay = calls.findIndex(call => call.name === 'play');
  assert.ok(firstPlay > lastRelease,
    'play() must follow every release, got ' + JSON.stringify(calls.map(c => c.name)));
});
