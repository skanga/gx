import assert from 'node:assert/strict';
import { appendFile, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { createGxAgent } from '../node.mjs';
import { local } from '../durable/local.mjs';

const [stage, directory, baseURL] = process.argv.slice(2);
const agent = createGxAgent({
  workspace: directory, stateDir: join(directory, 'profile'),
  model: 'fixture', apiKey: 'fixture', baseURL,
  durability: local({ dir: join(directory, 'workflow') }),
  confirm: () => true,
  tools: { record: {
    description: 'Record the operation', inputSchema: {type: 'object'}, idempotent: false,
    async execute() {
      await appendFile(join(directory, 'effects'), 'recorded\n');
      if (stage !== 'start') throw new Error('second worker repeated the operation');
      process.send({ running: true });
      return new Promise(() => {});
    },
  } },
});
const idFile = join(directory, 'session-id');
if (stage === 'start') {
  const id = await agent.newSessionId();
  await writeFile(idFile, id);
  await agent.session(id).prompt('Record once.', {messageId: 'original'}).result;
  throw new Error('the interrupted process unexpectedly finished its turn');
} else {
  try {
    const session = agent.session(await readFile(idFile, 'utf8'));
    assert.equal((await session.resume().result).stopReason, 'end_turn');
    const retry = await session.prompt('Record once.', {messageId: 'original'}).result;
    assert.equal(retry.repeated, true);
    assert.equal(retry.stopReason, 'end_turn');
    assert.equal(Buffer.from(await session.checkpoint()).subarray(0, 4).toString(), 'FXCP');
  } finally {
    await agent.close();
  }
}
