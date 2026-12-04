import type { ComponentType } from 'react'
import InspectionPlex from './pages/InspectionPlex'
import MCPlex from './pages/MCPlex'
import A2APlex from './pages/A2APlex'
import LLMPlex from './pages/LLMPlex'
import SkillsPlex from './pages/SkillsPlex'
import ClientPlex from './pages/ClientPlex'
import { QuotaOverview } from './pages/QuotaTabs'
import type { ModuleDescriptor } from './api/client'
import { moduleMeta, type ModuleMeta } from './moduleMeta'

export interface ConsoleModule extends ModuleMeta {
  component: ComponentType
}

const components: Record<string, ComponentType> = {
  inspectionplex: InspectionPlex, mcplex: MCPlex, a2aplex: A2APlex, llmplex: LLMPlex, skillsplex: SkillsPlex, clientplex: ClientPlex, quotaplex: QuotaOverview,
}

// Only components shipped with this console can execute. Discovery advertises
// availability; it never supplies JavaScript URLs or arbitrary navigation.
export const consoleModules: readonly ConsoleModule[] = moduleMeta.map((meta) => ({ ...meta, component: components[meta.name] }))

export function enabledConsoleModules(descriptors: readonly ModuleDescriptor[]): ConsoleModule[] {
  return consoleModules.filter((module) => descriptors.some((d) =>
    d.contract_version === 'v1' && d.name === module.name &&
    d.navigation?.some((entry) => entry.path === module.path),
  ))
}
