/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import type { BillingUsageSchema, BillingUsageUnit } from '../types'

// Seed Audio quotes minutes, but its measured quantity remains fractional seconds.
export function taskPriceUnit(
  schema: BillingUsageSchema | undefined,
  field: string
): BillingUsageUnit | 'minute' | undefined {
  const unit = schema?.[field]?.unit
  if (
    field === 'seconds' &&
    unit === 'second' &&
    schema?.audio_type?.enum?.includes('separation') &&
    schema.audio_type.enum.includes('dubbing')
  ) {
    return 'minute'
  }
  return unit
}

export function taskPriceScale(
  schema: BillingUsageSchema | undefined,
  field: string
): number {
  const unit = taskPriceUnit(schema, field)
  if (unit === 'minute') return 60
  if (unit === 'token') return 1_000_000
  return 1
}
