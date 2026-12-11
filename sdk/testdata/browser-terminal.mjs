import {createWorkspaceFS, createGxTerminal} from '../browser.mjs';

export async function checkBrowserTerminal(wasm) {
  globalThis.fs = createWorkspaceFS({'/project/answer.txt':'before\n'}, {writable:true});
  const handlers = new Map();
  function subscribe(name, callback) {
    handlers.set(name, callback);
    return () => handlers.delete(name);
  }
  const decoder = new TextDecoder();
  let screen = '', drained = false;
  const terminal = {
    cols:80, rows:24,
    write(bytes) {
      screen += decoder.decode(bytes, {stream:true});
      if (screen.includes('fixture answer')) answerSeen();
      if (screen.includes('Restored /project/answer.txt')) undoSeen();
    },
    drain() { drained = true; },
    onData: cb => subscribe('data', cb),
    onKeyData: cb => subscribe('key', cb),
    onResize: cb => subscribe('resize', cb),
  };
  const savedFetch = globalThis.fetch;
  let prompt, answerSeen, undoSeen;
  const undone = new Promise(resolve => { undoSeen = resolve; });
  const answer = new Promise(resolve => { answerSeen = resolve; });
  globalThis.fetch = async (url, init) => {
    if (String(url).endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    const body = JSON.parse(await new Response(init.body).text());
    prompt = body.messages.filter(m => m.role === 'user').at(-1)?.content;
    const edited = body.messages.some(m => m.role === 'tool');
    const delta = edited ? {content:'fixture answer'} : {tool_calls:[{index:0, id:'write', type:'function',
      function:{name:'write_file', arguments:JSON.stringify({path:'answer.txt', content:'after\n'})}}]};
    const frame = {choices:[{delta, finish_reason:edited ? 'stop' : 'tool_calls'}]};
    return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n',
      {headers:{'content-type':'text/event-stream'}});
  };
  const copies = [], urls = [], events = [];
  const options = {wasm, terminal, workspace:'/project', stateDir:'/profile', model:'fixture', apiKey:'fixture', permissionMode:'full-access',
    clipboard:{async writeText(text) {
      copies.push(text);
      if (copies.length === 1) throw new Error('fixture clipboard denied');
    }},
    async openUrl(url) { urls.push(url); return true; },
    onEvent(event) { events.push(event); },
  };
  const term = await createGxTerminal(options);
  try {
    await term.interactive;
    if (!drained || !screen.includes('gx')) throw new Error('composer missing at interactive readiness: ' + screen);
    terminal.cols = 60;
    handlers.get('resize')();
    term.write('remove me\x1b[97;9u\x1b[120;9u\x1b[120;9uhellx\x7fo\r');
    await Promise.race([answer, term.exited.then(() => { throw new Error('terminal exited before model answer'); })]);
    if (!JSON.stringify(prompt).includes('hello')) throw new Error('composer edit missing from prompt');
    if (decoder.decode(globalThis.fs.snapshot()['/project/answer.txt']) !== 'after\n') throw new Error('file edit failed');
    term.write('/copy\r/feedback\r/diff\r/undo\r');
    await Promise.race([undone, term.exited.then(() => { throw new Error('terminal exited before undo'); })]);
    if (!screen.includes('-before') || !screen.includes('+after') ||
        decoder.decode(globalThis.fs.snapshot()['/project/answer.txt']) !== 'before\n') {
      throw new Error('terminal could not review and undo the edit');
    }
    if (JSON.stringify(copies) !== JSON.stringify(['remove me', 'remove me', 'fixture answer']) || urls.length !== 1 ||
        urls[0] !== 'https://github.com/skanga/gx/issues/new' || !screen.includes('Copied to clipboard.') ||
        !events.some(e => e.type === 'clipboard.copy_error' && e.error?.message === 'fixture clipboard denied') ||
        !events.some(e => e.type === 'clipboard.copy' && e.length === 'fixture answer'.length)) {
      throw new Error('browser host did not receive the clipboard text or feedback URL');
    }
    handlers.get('data')('/versio');
    handlers.get('key')('n\r');
    term.write('/quit\r');
    if (await term.exited !== 0 || handlers.size || !screen.includes('gx> /version')) throw new Error('browser terminal command failed: ' + screen);
    if (screen.includes('Could not save prompt history') ||
        !Object.entries(globalThis.fs.snapshot()).some(([path, bytes]) =>
          path.startsWith('/profile/') && bytes && new TextDecoder().decode(bytes).includes('"hello"'))) {
      throw new Error('terminal did not save the edited prompt in profile history');
    }
    let openingLink;
    const pendingLink = new Promise(resolve => { openingLink = resolve; });
    const next = await createGxTerminal({...options, openUrl() {
      openingLink();
      return new Promise(() => {});
    }});
    await next.interactive;
    next.write('/feedback\r');
    await pendingLink;
    next.abort();
    if (await next.exited !== 130 || handlers.size) throw new Error('terminal abort left active subscriptions');
  } finally { term.abort(); globalThis.fetch = savedFetch; }
}
