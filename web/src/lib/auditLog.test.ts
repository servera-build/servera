import { describe, expect, it } from 'vitest'
import { AUDIT_KINDS, auditActor, auditAlone, auditDetails, auditSentence } from './auditLog'
import { absoluteTime } from './format'
import type { AuditActor, AuditEntry } from './types'

const ADA: AuditActor = { id: 'a1', kind: 'session', name: 'Ada', email: 'ada@example.com' }

const entry = (action: string, over: Partial<AuditEntry> = {}): AuditEntry => ({
  id: 'e1',
  at: '2026-07-01T10:00:00Z',
  action,
  actor: ADA,
  targetKind: action.split('.')[0],
  data: {},
  ...over,
})

const says = (action: string, targetName?: string, data: unknown = {}, over: Partial<AuditEntry> = {}) => auditSentence(entry(action, { targetName, data, ...over }))

describe('auditSentence', () => {
  it('says what was done to what', () => {
    expect(says('deployment.create', 'api')).toBe('deployed api')
    expect(says('service.create', 'api')).toBe('created the service api')
    expect(says('service.config.update', 'api', { config: {} })).toBe('changed the settings of api')
    expect(says('service.restore', 'api')).toBe('put back the service api')
    expect(says('changes.deploy', 'production', { services: 3 })).toBe('deployed the changes of 3 services in production')
    expect(says('tcp_proxy.create', undefined, { applicationPort: 5432, publicPort: 15432 })).toBe('opened port 15432 to the internet')
    expect(says('service.delete', 'api', { name: 'api', with: 'db' })).toBe('deleted the service api with db')
  })

  it('says that tables disappeared, and what became of them', () => {
    expect(says('database.tables_gone', 'postgres', { title: '14 tables disappeared from postgres' })).toBe('noticed that 14 tables disappeared from postgres')
    expect(says('database.tables_gone', 'postgres', { title: 'The table users in postgres was emptied' })).toBe('noticed that the table users in postgres was emptied')
    expect(says('database.bring_back', 'postgres')).toBe('brought the lost tables back into postgres')
  })

  it('says what became of a server that builds, and of one that is closed', () => {
    const said = (data: object) => says('node.update', 'hel1', data)
    expect(said({ buildServer: true })).toBe('made hel1 a build server')
    expect(said({ buildServer: false })).toBe('made hel1 an ordinary server')
    expect(said({ schedulable: false })).toBe('closed hel1 to new services')
    expect(said({ schedulable: true, buildServer: false })).toBe('opened hel1 to new services')
    expect(auditDetails(entry('node.update', { data: { buildServer: true } })).facts).toEqual([])
  })

  it('names the provider that people sign in with; entries from before it was kept say less', () => {
    expect(says('signin.scim.token.delete', undefined, { provider: 'Okta' })).toBe('turned off SCIM for Okta')
    expect(says('signin.scim.token.delete', undefined, { id: 'p1' })).toBe('turned off SCIM')
    expect(says('signin.provider.delete', undefined, { id: 'p1', name: 'Okta' })).toBe('removed Okta from signing in')
    expect(says('signin.provider.delete', undefined, { id: 'p1' })).toBe('removed a way to sign in')
  })

  it('says how a session began, and what became of a passkey', () => {
    expect(says('auth.login', undefined, { ip: '203.0.113.7' })).toBe('signed in')
    expect(says('auth.login', undefined, { ip: '203.0.113.7', passkey: '1Password' })).toBe('signed in with a passkey')
    expect(auditDetails(entry('auth.login', { data: { passkey: '1Password', passkeyId: '01a29d3e-1e74-768d-8efc-3597794ab6cd' } })).facts).toEqual([['Passkey', '1Password']])
    expect(says('auth.passkey.add', undefined, { passkey: '1Password' })).toBe('added the passkey 1Password')
    expect(says('auth.device.confirm')).toBe('confirmed their password in the app')
    expect(says('auth.device.confirm', undefined, { passkey: '1Password' })).toBe('confirmed with a passkey in the app')
    expect(says('auth.passkey.rename', undefined, { passkey: 'Laptop', was: '1Password' })).toBe('renamed the passkey 1Password to Laptop')
    expect(says('auth.passkey.remove', undefined, { passkey: '1Password' })).toBe('removed the passkey 1Password')
    expect(says('auth.passkey.refused', undefined, { passkey: '1Password' })).toBe('was not let in with the passkey 1Password, which may have been copied')
  })

  it('has words for what has no name, or no longer has one', () => {
    expect(says('volume.delete')).toBe('deleted a volume')
    expect(says('deployment.create')).toBe('deployed a deleted service')
    expect(says('monitor.delete')).toBe('removed an alert')
    expect(says('device.revoke')).toBe('signed out an app')
    expect(says('system.auto_upgrade', undefined, { on: true })).toBe('let Servera update itself')
    expect(says('system.auto_upgrade', undefined, { on: false })).toBe('stopped Servera from updating itself')
    expect(says('system.secrets', undefined, { signedOut: false })).toBe("replaced this installation's own secrets")
    expect(says('system.secrets', undefined, { signedOut: true })).toBe("replaced this installation's own secrets and signed everyone out")
  })

  it('says who was given a shared volume, and from whom it was taken', () => {
    const d = { name: 'web-volume', mountPath: '/in', serviceName: 'worker' }
    expect(says('volume.attach', 'web-volume', d)).toBe('gave worker the volume web-volume at /in')
    expect(says('volume.detach', undefined, d)).toBe('removed the volume web-volume from worker')
  })

  it('names one variable and counts several', () => {
    expect(says('variables.update', 'api', { set: ['API_KEY'], remove: null, seal: null })).toBe('set the variable API_KEY of api')
    expect(says('variables.update', 'api', { set: ['API_KEY'], seal: ['API_KEY'] })).toBe('set the variable API_KEY of api')
    expect(says('variables.update', 'api', { remove: ['OLD'] })).toBe('removed the variable OLD of api')
    expect(says('variables.update', 'api', { set: ['A', 'B'], remove: ['C'] })).toBe('changed 3 variables of api')
    expect(says('variables.update', 'api', { set: [], remove: null })).toBe('changed the variables of api')
    expect(says('shared_variables.update', 'production', { set: ['REGION'] })).toBe('set the shared variable REGION of production')
  })

  it('names the person it was about', () => {
    expect(says('workspace.invite', 'Acme', { email: 'sam@example.com', role: 'admin' })).toBe('invited sam@example.com as an admin')
    expect(says('workspace.member.role', 'Acme', { user: 'u2', role: 'member' }, { person: 'Sam' })).toBe('made Sam a member')
    expect(says('workspace.member.remove', 'Acme', { user: 'u2' }, { person: 'Sam' })).toBe('removed Sam')
    expect(says('workspace.member.remove', 'Acme', { user: 'a1' }, { person: 'Ada' })).toBe('left the workspace')
  })

  it('says a question and each of its ends', () => {
    const d = { what: 'delete postgres in shop / production', asker: 'Claude Code', token: 'CLI on laptop' }
    expect(says('approval.ask', undefined, d)).toBe('asked to delete postgres in shop / production')
    expect(says('approval.allow', undefined, d)).toBe('allowed Claude Code to delete postgres in shop / production')
    expect(says('approval.refuse', undefined, d)).toBe('did not allow Claude Code to delete postgres in shop / production')
    expect(says('approval.revoke', undefined, d)).toBe('took back the yes for Claude Code to delete postgres in shop / production')
    expect(says('approval.expire', undefined, d)).toBe('did not allow Claude Code to delete postgres in shop / production, because nobody answered')
    expect(says('token.update', 'CI', { name: 'CI', asks: false })).toBe('let the token CI go ahead without asking')
  })

  it('keeps a long command short', () => {
    const cmd = ['sh', '-c', 'cat /var/log/app.log | grep error | sort | uniq -c | sort -rn']
    expect(says('service.exec', 'api', { mode: 'cmd', cmd })).toMatch(/^ran sh -c cat .{30,40}… in api$/)
    expect(says('service.exec', 'api', { mode: 'shell', cmd: null })).toBe('opened a shell in api')
  })

  it('still says something for an action it does not know', () => {
    expect(says('widget.create', 'w1')).toBe('created the widget w1')
    expect(says('widget.paint_over', 'w1')).toBe('did widget paint over on w1')
  })
})

it('stands alone where nobody is named', () => {
  expect(auditAlone(entry('service.create', { targetName: 'api' }))).toBe('Created the service api')
  expect(auditAlone(entry('auth.email.change', { data: { from: 'a@example.com', to: 'b@example.com' } }))).toBe('Changed the email address from a@example.com to b@example.com')
  expect(auditAlone(entry('auth.password.change'))).toBe('Changed the password')
})

describe('auditActor', () => {
  const by = (actor: Partial<AuditActor>) => auditActor(entry('x', { actor: { ...ADA, ...actor } }))

  it('names a person, a token by its own name, and Servera', () => {
    expect(by({})).toBe('Ada')
    expect(by({ kind: 'device', token: 'iPhone' })).toBe('Ada')
    expect(by({ kind: 'token', token: 'Claude Code on laptop' })).toBe('Claude Code on laptop')
    expect(by({ kind: 'token' })).toBe('Ada’s token')
    expect(by({ kind: 'system', name: '' })).toBe('Servera')
  })
})

describe('auditDetails', () => {
  const id = '01a2b3c4-0000-7000-8000-000000000000'
  const of = (action: string, data: unknown) => auditDetails(entry(action, { targetName: 'api', data }))

  it('lists what the sentence does not say', () => {
    expect(of('variables.update', { environment: id, set: ['A', 'B'], remove: ['C'], seal: null }).facts).toEqual([
      ['Set', 'A, B'],
      ['Removed', 'C'],
    ])
    expect(of('auth.login', { ip: '192.0.2.1', twoStep: 'app' }).facts).toEqual([
      ['IP address', '192.0.2.1'],
      ['Second step', 'A code from their app'],
    ])
    expect(of('workspace.invite', { email: 'sam@example.com', role: 'viewer' }).facts).toEqual([])
    expect(auditDetails(entry('token.create', { targetKind: 'api_token', targetName: 'CI', data: { name: 'CI', role: 'member', projects: [id], expiresInDays: 90 } })).facts).toEqual([
      ['Access', 'Deploy'],
      ['Expires', 'After 90 days'],
    ])
    // The end it got, which may be sooner than the one asked for.
    expect(auditDetails(entry('token.create', { targetKind: 'api_token', targetName: 'CI', data: { name: 'CI', role: '', projects: null, expiresAt: '2027-01-22T10:00:00Z' } })).facts).toEqual([
      ['Expires', absoluteTime('2027-01-22T10:00:00Z')],
    ])
  })

  it('gives a question its facts, and a token what it was made to do', () => {
    expect(of('approval.ask', { what: 'delete postgres', asker: 'Codex', token: 'CI', facts: ['2.1 GB', '3 services use it'] }).facts).toEqual([
      ['Facts', '2.1 GB · 3 services use it'],
    ])
    expect(of('approval.allow', { what: 'delete postgres', asker: 'Codex', token: 'CI', on: '' }).facts).toEqual([['Token', 'CI']])
    expect(of('token.update', { name: 'api', asks: true }).facts).toEqual([])
    expect(of('token.create', { name: 'api', asks: false }).facts).toEqual([['Asks first', 'No']])
  })

  it('shows what is no line as it is stored', () => {
    expect(of('service.config.update', { environment: id, config: { replicas: 2 } })).toEqual({ facts: [], more: '{\n  "config": {\n    "replicas": 2\n  }\n}' })
    expect(of('service.delete', null)).toEqual({ facts: [], more: undefined })
  })
})

describe('AUDIT_KINDS', () => {
  it('has each kind of action once', () => {
    const actions = AUDIT_KINDS.flatMap((k) => k.actions)
    expect(new Set(actions).size).toBe(actions.length)
  })
})
