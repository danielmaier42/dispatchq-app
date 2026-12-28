import {Select, type SelectOption} from '@/components/ui/select'
import {useModels} from '@/lib/queries'

// isCodexAlias reports whether a stored name is another spelling of a listed
// Codex family: "sol" is on the list, but "gpt-sol" and "Sol" mean the same.
// Other providers' names are passed on as written, so theirs are not matched.
function isCodexAlias(models: {id: string}[], name: string) {
  const family = name.trim().toLowerCase().replace(/^gpt-/, '')
  return models.some((m) => m.id === family) && models.some((m) => /^gpt-\d/.test(m.id))
}

// ModelSelect offers what a provider suggests (or the global catalog with no
// provider). A stored model the list does not contain is kept and marked
// custom: a catalog is a suggestion, and a setting must never lose the model it
// was given because discovery came back short.
export function ModelSelect({
  provider = '',
  value,
  onValueChange,
  emptyLabel,
  disabled,
  id,
  className,
}: {
  provider?: string
  value: string
  onValueChange: (v: string) => void
  emptyLabel: string
  disabled?: boolean
  id?: string
  className?: string
}) {
  const models = useModels(provider).data ?? []
  const options: SelectOption[] = [
    {value: '', label: emptyLabel},
    ...models.map((m) => ({value: m.id, label: m.label})),
  ]
  if (value && !models.some((m) => m.id === value)) {
    options.push({value, label: `${value} (${isCodexAlias(models, value) ? 'latest' : 'custom'})`})
  }
  return (
    <Select
      id={id}
      className={className}
      value={value}
      onValueChange={onValueChange}
      options={options}
      disabled={disabled}
    />
  )
}
