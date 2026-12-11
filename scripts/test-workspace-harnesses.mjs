// Exercise two native CLIs against loopback fixtures. Only inference is scripted.
import assert from 'node:assert/strict'
import { execFile, spawnSync } from 'node:child_process'
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { dirname, isAbsolute, join } from 'node:path'
import { promisify } from 'node:util'
import { fileURLToPath } from 'node:url'

const exec = promisify(execFile)
const script = fileURLToPath(import.meta.url)
const worktree = fileURLToPath(new URL('..', import.meta.url))
const piModel = 'localfixture/first'
const alternatePiModel = 'localfixture/second'
const claudeModel = 'claude-sonnet-4-6'
const reviewModel = 'claude-haiku-4-5-20251001'
const piFlags = ['--offline', '--no-extensions', '--no-mcp', '--no-skills', '--no-prompt-templates',
  '--no-context-files', '--no-tools', '--no-approve', '--no-session']
const privateMarker = 'UNSELECTED_PRIVATE_FIXTURE'

async function piAdapter(pi, flag, model) {
  assert.equal(flag, '--model')
  const input = await readFile('/dev/stdin', 'utf8')
  const run = spawnSync(pi, [...piFlags, '--print', '--mode', 'json', '--model', model], {
    input, encoding: 'utf8', timeout: 20_000,
  })
  assert.equal(run.status, 0)
  const events = run.stdout.trim().split('\n').map(JSON.parse)
  const message = events.findLast(e => e.type === 'message_end' && e.message.role === 'assistant')?.message
  assert.equal(events[0].type, 'session')
  assert.equal(events.at(-1).type, 'agent_settled')
  assert.equal(events.at(-1).aborted, false)
  assert.equal(message?.stopReason, 'stop')
  assert.equal(message.provider + '/' + message.model, model)
  assert.ok(!events.some(e => e.type.startsWith('tool_execution_')))
  console.log(JSON.stringify({session: events[0].id, text: message.content.map(block => block.text).join('')}))
}

function answerFor(task, harness, model) {
  switch (task.role) {
    case 'planning':
      assert.equal(harness, 'claude')
      assert.equal(model, claudeModel)
      return JSON.stringify({goal: 'Hand off an API contract', tickets: [
        {id: 'api', title: 'Update API', brief: 'Publish the contract', agent: 'pi', write: ['api.txt'], checks: ['api']},
        {id: 'client', title: 'Update client', brief: 'Use the API contract', agent: 'client', depends: ['api'],
          read: ['api.txt'], write: ['client.txt'], checks: ['client']},
      ]})
    case 'development':
      if (task.ticket.id === 'api') {
        assert.equal(harness, 'pi')
        assert.equal('localfixture/' + model, piModel)
        assert.deepEqual(task.files, {'api.txt': 'original API\n'})
        return JSON.stringify({changes: [{path: 'api.txt', content: 'contract v2\n'}]})
      }
      assert.equal(task.ticket.id, 'client')
      assert.equal(harness, 'claude')
      assert.equal(model, claudeModel)
      assert.deepEqual(task.files, {'api.txt': 'contract v2\n', 'client.txt': 'original client\n'})
      return JSON.stringify({changes: [{path: 'client.txt', content: 'client uses contract v2\n'}]})
    case 'review':
      assert.equal(harness, 'claude')
      assert.equal(model, reviewModel)
      assert.match(task.candidate_digest, /^[a-f0-9]{64}$/)
      assert.match(task.patch, new RegExp('\\+' + (task.ticket.id === 'api' ? 'contract v2' : 'client uses contract v2')))
      assert.equal(task.tests[0].exit, 0)
      return JSON.stringify({verdict: 'approve', reason: 'The reviewed patch and check match the ticket.'})
    default:
      assert.equal(harness, 'claude')
      assert.equal(model, claudeModel)
      assert.equal(task.role, 'summary')
      return 'The contract and client checks passed.'
  }
}

function sendAnswer(response, harness, model, text) {
  response.writeHead(200, {'content-type': 'text/event-stream'})
  if (harness === 'pi') {
    const chunk = (delta, finish_reason = null) => 'data: ' + JSON.stringify({
      id: 'pi-fixture', object: 'chat.completion.chunk', created: 1, model,
      choices: [{index: 0, delta, finish_reason}],
    }) + '\n\n'
    response.end(chunk({role: 'assistant'}) + chunk({content: text}) + chunk({}, 'stop') + 'data: [DONE]\n\n')
    return
  }
  const event = (type, data) => response.write('event: ' + type + '\ndata: ' + JSON.stringify({type, ...data}) + '\n\n')
  event('message_start', {message: {id: 'msg_fixture', type: 'message', role: 'assistant', model, content: [],
    stop_reason: null, stop_sequence: null, usage: {input_tokens: 10, output_tokens: 0}}})
  event('content_block_start', {index: 0, content_block: {type: 'text', text: ''}})
  event('content_block_delta', {index: 0, delta: {type: 'text_delta', text}})
  event('content_block_stop', {index: 0})
  event('message_delta', {delta: {stop_reason: 'end_turn', stop_sequence: null}, usage: {output_tokens: 10}})
  event('message_stop', {})
  response.end()
}

async function exercise(claude, pi, sandbox) {
  assert.ok([claude, pi, sandbox].every(p => p && isAbsolute(p)),
    'usage: node scripts/test-workspace-harnesses.mjs /absolute/claude /absolute/pi /absolute/bwrap')
  const root = await mkdtemp('/tmp/bean-harnesses-')
  const calls = []
  const faults = []
  const server = createServer(async (request, response) => {
    try {
      const url = new URL(request.url, 'http://localhost')
      assert.ok(['/v1/chat/completions', '/v1/messages'].includes(url.pathname), url.pathname)
      const harness = url.pathname === '/v1/messages' ? 'claude' : 'pi'
      let raw = ''
      for await (const chunk of request) raw += chunk
      assert.ok(!raw.includes(privateMarker))
      const payload = JSON.parse(raw)
      assert.equal(payload.tools?.length ?? 0, 0)
      const user = payload.messages.findLast(m => m.role === 'user').content
      const input = typeof user === 'string' ? user : user.find(block => block.text?.trimStart().startsWith('{"role"')).text
      const task = JSON.parse(input)
      const text = answerFor(task, harness, payload.model)
      calls.push([harness, task.role, task.ticket?.id ?? ''])
      sendAnswer(response, harness, payload.model, text)
    } catch (err) {
      faults.push(err.message)
      if (!response.headersSent) response.writeHead(400, {'content-type': 'application/json'})
      response.end(JSON.stringify({type: 'error', error: {type: 'invalid_request_error', message: 'Fixture rejected request'}}))
    }
  })
  try {
    await new Promise((ready, reject) => server.once('error', reject).listen(0, '127.0.0.1', ready))
    const endpoint = 'http://127.0.0.1:' + server.address().port
    const bean = join(root, 'bean')
    await exec('go', ['build', '-o', bean, './cmd/bean'], {cwd: worktree})
    const piDir = join(root, 'pi')
    const home = join(root, 'home')
    const repo = join(root, 'repo')
    await Promise.all([mkdir(piDir), mkdir(home), mkdir(repo)])
    const env = {HOME: home, PATH: dirname(process.execPath) + ':/usr/bin:/bin', LANG: 'C.UTF-8',
      PI_CODING_AGENT_DIR: piDir, PI_OFFLINE: '1', PI_TELEMETRY: '0',
      ANTHROPIC_API_KEY: 'synthetic-only', ANTHROPIC_BASE_URL: endpoint, DISABLE_TELEMETRY: '1',
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: '1'}
    await writeFile(join(piDir, 'models.json'), JSON.stringify({providers: {localfixture: {
      baseUrl: endpoint + '/v1', api: 'openai-completions', apiKey: 'synthetic-only',
      models: ['first', 'second'].map(id => ({id, name: id, reasoning: false, input: ['text'],
        contextWindow: 64000, maxTokens: 2000})),
    }}}))
    const original = {'api.txt': 'original API\n', 'client.txt': 'original client\n', 'private.txt': privateMarker}
    for (const [name, contents] of Object.entries(original)) await writeFile(join(repo, name), contents)
    const git = (...args) => exec('git', args, {env, cwd: repo})
    await git('init', '-q')
    await git('add', '.')
    await git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'Initial files')
    const config = join(root, 'config.json')
    const profile = join(root, 'pi.json')
    const claudeProfile = model => ({kind: 'claude', command: claude, model})
    await writeFile(config, JSON.stringify({main: 'lead', reviewer: 'reviewer', sandbox,
      agents: {lead: claudeProfile(claudeModel), client: claudeProfile(claudeModel), reviewer: claudeProfile(reviewModel)},
      checks: {api: {argv: ['/bin/grep', '-Fxq', 'contract v2', 'api.txt']},
        client: {argv: ['/bin/grep', '-Fxq', 'client uses contract v2', 'client.txt']}},
    }))
    await writeFile(profile, JSON.stringify({kind: 'command', command: process.execPath,
      args: [script, 'pi-adapter', pi], model_flag: '--model',
      models_argv: [pi, ...piFlags, '--list-models'],
    }))

    const cli = async (...args) => (await exec(bean, ['workspace', '--state', join(root, 'state'), ...args],
      {env, timeout: 45_000})).stdout
    await cli('init', repo, config)
    await cli('set-agent', 'pi', profile)
    const catalog = await cli('models', 'pi')
    assert.match(catalog, /localfixture +first/)
    assert.match(catalog, /localfixture +second/)
    assert.deepEqual(calls, [])
    await cli('use-model', 'pi', piModel)
    const draft = JSON.parse(await cli('plan', 'Update the API and its client'))
    await cli('run')
    assert.deepEqual(calls, [['claude', 'planning', '']])
    await cli('approve', draft.digest)
    await cli('use-model', 'pi', alternatePiModel)
    await cli('run')
    const state = JSON.parse(await cli('status'))
    const issue = state.issues[0]
    assert.equal(issue.phase, 'awaiting_acceptance', JSON.stringify({phase: issue.phase, runs: issue.runs, faults}))
    assert.deepEqual(faults, [])
    assert.deepEqual(calls, [['claude', 'planning', ''], ['pi', 'development', 'api'], ['claude', 'review', 'api'],
      ['claude', 'development', 'client'], ['claude', 'review', 'client'], ['claude', 'summary', '']])
    const receipts = await Promise.all(['api', 'client'].map(async id => JSON.parse(await cli('receipt', '1', id, '1'))))
    for (const receipt of receipts) {
      assert.match(receipt.session, /^[a-f0-9-]{36}$/)
      assert.equal(receipt.tests[0].exit, 0)
    }
    assert.notEqual(receipts[0].session, receipts[1].session)
    assert.equal(issue.plan.config.agents.pi.model, piModel)
    assert.equal(state.config.agents.pi.model, alternatePiModel)
    const patch = await cli('patch', '1')
    assert.match(patch, /\+contract v2/)
    assert.match(patch, /\+client uses contract v2/)
    await assert.rejects(cli('accept', '1', issue.runs.api.attempts[0].candidate))
    await cli('accept', '1', issue.final)
    assert.equal(JSON.parse(await cli('status')).issues[0].phase, 'accepted')
    for (const [name, contents] of Object.entries(original)) assert.equal(await readFile(join(repo, name), 'utf8'), contents)
    console.log(JSON.stringify({inference: 'loopback fixture', calls, finalDigest: issue.final, delivered: 2, accepted: true}))
  } catch (error) {
    if (faults.length) console.error(faults)
    throw error
  } finally {
    await new Promise(resolve => server.close(resolve))
    await rm(root, {recursive: true, force: true})
  }
}

const [, , first, ...rest] = process.argv
if (first === 'pi-adapter') await piAdapter(...rest)
else await exercise(first, ...rest)
