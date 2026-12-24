import { Input } from '@/components/ui/Input'
import { Ext } from '@/components/ui/Steps'
import { useWants } from '@/components/ui/wants'

/** The token that reads an account on Railway, or the key of a Dokploy, with the place to make one, and what becomes of it. */
export function TokenField({
  label = 'Railway token',
  create = 'https://railway.com/account/tokens',
  wants = 'Paste the token',
  value,
  onChange,
  error: given,
  note,
  autoFocus,
}: {
  label?: string
  /** Where one is made; empty where that is not known. */
  create?: string
  wants?: string
  value: string
  onChange: (v: string) => void
  error?: string
  note: string
  autoFocus?: boolean
}) {
  const { at, said } = useWants(!value.trim() && wants)
  const error = given ?? said
  return (
    <div {...at} className="flex flex-col gap-2">
      <div className="flex items-baseline justify-between gap-3 text-body">
        <label htmlFor="railway-token" className="font-medium">
          {label}
        </label>
        {create && <Ext href={create}>Create One</Ext>}
      </div>
      <Input
        id="railway-token"
        type="password"
        autoComplete="off"
        autoFocus={autoFocus}
        spellCheck={false}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-invalid={!!error}
        aria-describedby="railway-token-note"
      />
      <p id="railway-token-note" role={error ? 'alert' : undefined} className={error ? 'text-caption text-danger' : 'text-caption text-fg-muted'}>
        {error ?? note}
      </p>
    </div>
  )
}

/** Where a Dokploy is opened. */
export function AddressField({
  value,
  onChange,
  error: given,
  plain,
  autoFocus,
}: {
  value: string
  onChange: (v: string) => void
  error?: string
  /** The address that was refused, as it is plain HTTP on the internet. */
  plain?: string
  autoFocus?: boolean
}) {
  const { at, said } = useWants(!value.trim() && 'Enter the address you open Dokploy at')
  const error = given ?? said
  // The server takes addresses that are none to a browser, such as http://203.0.113.300.
  const refused = plain && URL.canParse(plain) ? new URL(plain) : undefined
  return (
    <div {...at} className="flex flex-col gap-2">
      <label htmlFor="dokploy-address" className="text-body font-medium">
        Dokploy address
      </label>
      <Input
        id="dokploy-address"
        inputMode="url"
        autoComplete="off"
        autoCapitalize="off"
        autoFocus={autoFocus}
        spellCheck={false}
        placeholder="https://dokploy.example.com"
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-invalid={!!error || !!plain}
        aria-describedby={error || plain ? 'dokploy-address-note' : undefined}
      />
      {error && (
        <p id="dokploy-address-note" role="alert" className="text-caption text-danger">
          {error}
        </p>
      )}
      {plain && !error && (
        <div id="dokploy-address-note" role="alert" className="text-caption text-pretty text-fg-muted">
          <p className="text-danger">The project’s passwords would cross the internet unencrypted. Give Dokploy a domain with HTTPS first:</p>
          <ol className="mt-2 flex list-decimal flex-col gap-1 pl-4">
            <li>At your DNS provider, add an A record for a name such as dokploy.example.com that points to {refused && /^[\d.]+$/.test(refused.hostname) ? refused.hostname : 'the IP address of its server'}</li>
            <li>
              In Dokploy, open {refused ? <Ext href={new URL('/dashboard/settings/server', refused).href}>Settings → Web Server</Ext> : 'Settings → Web Server'}
            </li>
            <li>Under Server Domain, enter that name and your email, turn HTTPS on, choose Let’s Encrypt and save</li>
            <li>Once Dokploy opens at https:// with that name, enter it here</li>
          </ol>
        </div>
      )}
    </div>
  )
}
