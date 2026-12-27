import {cleanup, render, screen} from '@testing-library/react'
import {afterEach, describe, expect, it, vi} from 'vitest'
import {ModelSelect} from './model-select'

vi.mock('@/lib/queries', () => ({useModels: () => ({data: [{id: 'sol', label: 'Sol (latest)'}]})}))

afterEach(cleanup)

describe('ModelSelect', () => {
  it.each([
    ['sol', 'Sol (latest)'],
    ['gpt-sol', 'gpt-sol (latest)'],
    ['gpt-77-sol', 'gpt-77-sol (custom)'],
  ])('labels %s as %s', (value, label) => {
    render(<ModelSelect value={value} onValueChange={() => {}} emptyLabel="Default" />)
    expect(screen.getByRole('combobox').textContent).toBe(label)
  })
})
