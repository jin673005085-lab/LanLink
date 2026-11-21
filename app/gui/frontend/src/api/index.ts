import { createMock } from './mock'
import { selectNativeApi } from './real'
import type { Api } from './types'

export async function loadApi(): Promise<Api> {
  const { active, api } = await selectNativeApi()
  if (active && api) return api
  return { ...createMock(), clipboard: api?.clipboard, exportFile: api?.exportFile }
}
