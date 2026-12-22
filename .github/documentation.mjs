import fs from 'node:fs'
import { execFileSync } from 'node:child_process'
import assert from 'node:assert/strict'

const read = path => JSON.parse(fs.readFileSync(path, 'utf8'))
const config = read('.github/documentation.json')
const git = (...args) => execFileSync('git', args, {encoding:'utf8'}).trimEnd()
const schema = read('docs/handoff.schema.json')
function validate(data) {
  assert.equal(config.version, 1)
  assert.equal(data.project, config.project)
  assert.deepEqual(Object.keys(data).sort(), Object.keys(schema.properties).sort())
  for (const [key, rule] of Object.entries(schema.properties)) {
    const v = data[key]
    if ('const' in rule) assert.equal(v, rule.const, key)
    if (rule.enum) assert(rule.enum.includes(v), key)
    if (rule.type === 'boolean') assert.equal(typeof v, 'boolean', key)
    if (rule.type === 'string') {
      assert(typeof v === 'string' && v.trim(), key)
      if (rule.pattern) assert(new RegExp(rule.pattern).test(v), key)
    }
    if (rule.type === 'array') {
      assert(Array.isArray(v) && v.length && v.every(p => typeof p === 'string' &&
        new RegExp(rule.items.pattern).test(p) && p.startsWith('/projects/'+config.project+'/')), key)
    }
  }
}
const event = read(process.env.GITHUB_EVENT_PATH).pull_request
const lines = (event.body || '').split(/\r?\n/).filter(l => /^Docs:/.test(l))
assert(lines.length, 'Include Docs: disposition | reason in PR description')
const files = git('diff','--no-renames','--name-only','-z',event.base.sha+'...'+event.head.sha).split('\0').filter(Boolean)
const staged = files.filter(f => f.startsWith('docs/handoffs/'))
for (const line of lines) {
  const [kind, ...parts] = line.split('|').map(s => s.trim())
  assert(['Docs: UPDATED','Docs: UNCHANGED','Docs: BLOCKED','Docs: STAGED','Docs: DEFERRED'].includes(kind) && parts[0], 'Invalid Docs line')
  if (kind === 'Docs: STAGED') assert(staged.includes(parts[0]), 'Missing changed handoff')
  if (kind === 'Docs: DEFERRED') assert(/^#[1-9]\d*$/.test(parts[1]) && parts[2], 'Supply owner, #issue and reason')
  if (['Docs: BLOCKED','Docs: DEFERRED'].includes(kind)) console.log('::warning::Open documentation obligation')
  if (kind === 'Docs: UNCHANGED') assert.equal(lines.length,1)
}
for (const path of staged) {
  assert(/^docs\/handoffs\/[a-z0-9-]+\.json$/.test(path))
  assert(lines.some(l => l.trim() === 'Docs: STAGED | '+path), 'Declare each staged file')
  const data = read(path)
  validate(data)
  git('merge-base','--is-ancestor',data.revision,event.head.sha)
  assert.equal(git('cat-file','-t',data.revision+':'+data.evidence),'blob')
}
console.log('Review documentation impact for', config.project, files.length, 'changed files. Check:', config.references.join(', '))
