import { StackMark } from '@/components/StackMark'
import type { Stack } from '@/lib/types'

/** What the list does not say of the template in view: what it is for, its licence and where it comes from. */
export function TemplateCard({ template: { icon, description, license, website, saved } }: { template: Stack }) {
  return (
    <div className="px-5 pt-3 pb-6">
      <StackMark icon={icon} className="size-14" />
      <p className="mt-5 text-lead leading-relaxed text-pretty">{description}</p>
      {saved ? (
        saved.description && <p className="mt-3 text-caption leading-relaxed text-fg-subtle">{saved.services.map((s) => s.name).join(', ')}</p>
      ) : (
        <p className="mt-3 text-caption leading-relaxed text-fg-subtle">
          {license}
          <br />
          <a href={website} target="_blank" rel="noreferrer" tabIndex={-1} className="transition-colors hover:text-fg">
            {website.replace(/^https?:\/\/(?:www\.)?|\/$/g, '')}
          </a>
        </p>
      )}
    </div>
  )
}
