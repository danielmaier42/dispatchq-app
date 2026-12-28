import {cleanup, render, screen} from '@testing-library/react'
import {afterEach, describe, expect, it, vi} from 'vitest'
import {ModelSelect} from './model-select'

const catalogs: Record<string, {id: string; label: string}[]> = {
  codex: [
    {id: 'sol', label: 'Sol (latest)'},
    {id: 'gpt-6.2-sol', label: 'GPT-6.2 Sol'},
  ],
  'codex-elsewhere': [{id: 'gpt-6.2-sol', label: 'GPT-6.2 Sol'}],
  claude: [{id: 'opus', label: 'Opus (latest)'}],
}

vi.mock('@/lib/queries', () => ({useModels: (provider: string) => ({data: catalogs[provider]})}))

afterEach(cleanup)

describe('ModelSelect', () => {
  it.each([
    ['codex', 'sol', 'Sol (latest)'],
    ['codex', 'gpt-sol', 'gpt-sol (latest)'],
    ['codex', 'Sol', 'Sol (latest)'],
    ['codex', 'GPT-Sol', 'GPT-Sol (latest)'],
    ['codex', ' gpt-sol ', 'gpt-sol (latest)'],
    ['codex', 'gpt-77-sol', 'gpt-77-sol (custom)'],
    ['codex-elsewhere', 'Sol', 'Sol (custom)'],
    ['claude', 'gpt-opus', 'gpt-opus (custom)'],
  ])('on %s labels "%s" as %s', (provider, value, label) => {
    render(<ModelSelect provider={provider} value={value} onValueChange={() => {}} emptyLabel="Default" />)
    expect(screen.getByRole('combobox').textContent?.trim().replace(/\s+/g, ' ')).toBe(label)
  })
})
