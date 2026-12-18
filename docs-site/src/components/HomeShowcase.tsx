import {useId, useRef, useState, type KeyboardEvent, type ReactNode} from 'react';
import Link from '@docusaurus/Link';
import useBaseUrl from '@docusaurus/useBaseUrl';
import CodeBlock from '@theme/CodeBlock';
import Heading from '@theme/Heading';
import styles from './HomeShowcase.module.css';

function useTabState<T extends string>(keys: readonly T[], initial: T) {
  const [selected, setSelected] = useState<T>(initial);
  const refs = useRef<Array<HTMLButtonElement | null>>([]);
  const onKeyDown = (event: KeyboardEvent<HTMLButtonElement>, index: number) => {
    let nextIndex: number | null = null;
    if (event.key === 'ArrowRight') nextIndex = (index + 1) % keys.length;
    else if (event.key === 'ArrowLeft') nextIndex = (index - 1 + keys.length) % keys.length;
    else if (event.key === 'Home') nextIndex = 0;
    else if (event.key === 'End') nextIndex = keys.length - 1;
    if (nextIndex !== null) {
      event.preventDefault();
      setSelected(keys[nextIndex]);
      refs.current[nextIndex]?.focus();
    }
  };
  const setRef = (index: number) => (el: HTMLButtonElement | null) => {
    refs.current[index] = el;
  };
  return {selected, setSelected, onKeyDown, setRef};
}

const QUOTA_DEMO = [
  'aiplex dev --detach --quota --no-default-origins',
  'aiplex budgets create personal \\',
  '  --user developer@localhost --unit requests \\',
  '  --amount 1 --window rolling --hours 1',
  'aiplex dev try',
  'aiplex dev try',
  'aiplex budgets status personal',
  'aiplex budgets status dev-team-daily',
].join('\n');

const INSTALL_TABS = [
  {
    id: 'homebrew',
    label: 'Homebrew',
    command: 'brew install vamsiramakrishnan/tap/aiplex',
    note: 'macOS or Linux.',
  },
  {
    id: 'shell',
    label: 'Shell',
    command: 'curl -fsSL https://raw.githubusercontent.com/vamsiramakrishnan/aiplex/main/install.sh | bash',
    note: 'macOS, Linux or Git Bash. Make sure the install directory is on PATH.',
  },
  {
    id: 'source',
    label: 'Source',
    command:
      'git clone https://github.com/vamsiramakrishnan/aiplex.git\ncd aiplex && make console && make build\nexport PATH="$PWD/bin:$PATH"',
    note: 'Build with Go 1.26.12+, Make and Node 24.15+ LTS or 26 LTS.',
  },
] as const;

export function InstallSnippet(): ReactNode {
  const baseId = useId();
  const keys = INSTALL_TABS.map((t) => t.id);
  const {selected, setSelected, onKeyDown, setRef} = useTabState(keys, 'homebrew');

  return (
    <div className={styles.card}>
      <div className={styles.cardHeader}>
        <div
          className={styles.tablist}
          role="tablist"
          aria-label="Install AIPlex"
        >
          {INSTALL_TABS.map((tab, i) => {
            const isSelected = tab.id === selected;
            return (
              <button
                key={tab.id}
                ref={setRef(i)}
                id={`${baseId}-install-tab-${tab.id}`}
                type="button"
                role="tab"
                aria-selected={isSelected}
                tabIndex={isSelected ? 0 : -1}
                className={styles.tab}
                onClick={() => setSelected(tab.id)}
                onKeyDown={(e) => onKeyDown(e, i)}
              >
                {tab.label}
              </button>
            );
          })}
        </div>
      </div>

      {INSTALL_TABS.map((tab) => {
        const isSelected = tab.id === selected;
        return (
          <div
            key={tab.id}
            role="tabpanel"
            aria-labelledby={`${baseId}-install-tab-${tab.id}`}
            tabIndex={isSelected ? 0 : undefined}
            hidden={!isSelected}
          >
            <div className={styles.panelInner}>
              <CodeBlock language="bash">{[tab.command, QUOTA_DEMO].join('\n')}</CodeBlock>
              <p className={styles.panelNote}>
                {tab.note} Use a fresh shell. The mock model replies once. The second call fails
                because the personal allowance is spent while the team still has 999 requests.
                Run <code>aiplex dev stop</code> to clean up.
              </p>
            </div>
          </div>
        );
      })}
    </div>
  );
}

const WORKFLOW_STEPS = [
  {
    id: 'local',
    tab: '1. Try a tool',
    title: 'Spend the next request on a tool',
    summary:
      'Continue the demo above. Increase just the personal limit from one to two. Use the extra request to call a mock MCP tool.',
    command:
      'aiplex budgets update personal --amount 2\naiplex mcp connections call local-tools echo --args \'{"text":"hello"}\'\naiplex budgets status personal',
    outcome:
      'The tool replies hello. The first model call and the tool call used two requests. The rejected call used none.',
    ctaLabel: '5-minute quickstart',
    ctaTo: '/docs/getting-started/local-development',
  },
  {
    id: 'budget',
    tab: '2. Preview a team',
    title: 'Test a group allowance before routing traffic',
    summary:
      'Create a weekly limit for engineering in the demo. Preview the budgets that would apply to a member using the local access point.',
    command:
      'aiplex budgets create team --group eng --unit requests --amount 250 --window week\naiplex budgets preview --group eng --access-point local',
    outcome:
      'The preview lists team and dev-team-daily. It spends no quota. Real requests use verified group membership.',
    ctaLabel: 'Set up team and agent quotas',
    ctaTo: '/docs/guides/quotaplex',
  },
  {
    id: 'govern',
    tab: '3. Check routing',
    title: 'Inspect both model backends',
    summary:
      'Simulate the local failover route to see which backends pass the current policy.',
    command:
      'aiplex access-points simulate local --model mock-gpt-ha --expect eligible',
    outcome:
      'Two backends are eligible. The simulator sends no prompt. A real call must still have enough budget.',
    ctaLabel: 'Configure model routes',
    ctaTo: '/docs/guides/llmplex',
  },
  {
    id: 'harness',
    tab: '4. Connect a client',
    title: 'Preview Claude Code settings',
    summary:
      'Inspect the proposed model and telemetry settings before deciding whether to connect your client.',
    command:
      'aiplex connect local --client claude-code --with-telemetry aiplex --dry-run',
    outcome:
      'The preview leaves your files unchanged. After connecting, check a request ID in the usage ledger to verify traffic.',
    ctaLabel: 'Connect your coding tool',
    ctaTo: '/docs/getting-started/connect-client',
  },
  {
    id: 'branchyard',
    tab: '5. Branchyard',
    title: 'Check capacity before starting another sandbox',
    summary:
      'Use an operator account to inspect the tenant’s CPU, memory and storage limits. Check which leases belong to delegated work.',
    command: 'aiplex config check\naiplex sandboxes policy get\naiplex sandboxes list -o wide',
    outcome:
      'Each child holds its own capacity until the scheduler confirms teardown. Check the runtime before reconciling a lease. Model spend has a separate budget.',
    ctaLabel: 'Set up SandboxPlex',
    ctaTo: '/docs/library/sandboxplex',
  },
] as const;

export function WorkflowShowcase(): ReactNode {
  const baseId = useId();
  const keys = WORKFLOW_STEPS.map((s) => s.id);
  const {selected, setSelected, onKeyDown, setRef} = useTabState(keys, 'local');

  return (
    <div className={styles.card}>
      <div className={styles.cardHeader}>
        <div
          className={styles.tablist}
          role="tablist"
          aria-label="Core AIPlex workflows"
        >
          {WORKFLOW_STEPS.map((step, i) => {
            const isSelected = step.id === selected;
            return (
              <button
                key={step.id}
                ref={setRef(i)}
                id={`${baseId}-wf-tab-${step.id}`}
                type="button"
                role="tab"
                aria-selected={isSelected}
                tabIndex={isSelected ? 0 : -1}
                className={styles.tab}
                onClick={() => setSelected(step.id)}
                onKeyDown={(e) => onKeyDown(e, i)}
              >
                {step.tab}
              </button>
            );
          })}
        </div>
      </div>

      {WORKFLOW_STEPS.map((step) => {
        const isSelected = step.id === selected;
        return (
          <div
            key={step.id}
            role="tabpanel"
            aria-labelledby={`${baseId}-wf-tab-${step.id}`}
            tabIndex={isSelected ? 0 : undefined}
            hidden={!isSelected}
          >
            <div className={styles.workflowGrid}>
              <div className={styles.workflowCopy}>
                <Heading as="h3" className={styles.panelTitle}>
                  {step.title}
                </Heading>
                <p className={styles.panelSummary}>{step.summary}</p>
                <div className={styles.outcomeBox}>
                  <strong>What happens</strong>
                  <p>{step.outcome}</p>
                </div>
                <Link className={styles.inlineLink} to={step.ctaTo}>
                  {step.ctaLabel} <span aria-hidden="true">→</span>
                </Link>
              </div>
              <div className={styles.workflowCode}>
                <CodeBlock language="bash">{step.command}</CodeBlock>
              </div>
            </div>
          </div>
        );
      })}
    </div>
  );
}

const CONSOLE_TABS = [
  {
    id: 'overview',
    label: 'Workspace overview',
    img: 'img/console/overview.webp',
    width: 2880,
    height: 1800,
    alt: 'Overview screen showing tracked callers, access points, 24h requests, unpriced records banner, and callers table.',
    caption:
      'See every active user, agent, and client on one screen, along with denied requests and unpriced records that need prices.',
  },
  {
    id: 'costs',
    label: 'Model costs',
    img: 'img/console/llmplex-costs.webp',
    width: 2880,
    height: 1800,
    alt: 'LLMPlex Costs screen showing per-model requests, tokens, and estimated USD costs, displaying missing usage as unknown rather than zero.',
    caption:
      'Break down requests, input/output/cached tokens, and cost per model. Missing counts always render as "unknown", never $0.00.',
  },
  {
    id: 'mcplex',
    label: 'Tool policy dry-run',
    img: 'img/console/mcplex-dry-run.webp',
    width: 2880,
    height: 1800,
    alt: 'MCPlex tool policy dry-run screen showing a deny decision, caller error message, and per-rule CEL evaluation trace.',
    caption:
      'Test CEL tool rules safely before saving or rolling them out, with a step-by-step trace of which rule allowed or blocked a call.',
  },
  {
    id: 'budgets',
    label: 'Shared budgets',
    img: 'img/console/quotaplex-budgets.webp',
    width: 2880,
    height: 2800,
    alt: 'QuotaPlex Budgets screen showing team spend limits, live consumed/reserved balances, alert thresholds, and top spenders.',
    caption:
      'Inspect live spent and reserved exposure per team budget, threshold crossings (50%, 80%, 100%), and top spenders.',
  },
] as const;

export function ConsolePreview(): ReactNode {
  const baseId = useId();
  const keys = CONSOLE_TABS.map((t) => t.id);
  const {selected, setSelected, onKeyDown, setRef} = useTabState(keys, 'overview');

  const imgUrls = {
    overview: useBaseUrl('img/console/overview.webp'),
    costs: useBaseUrl('img/console/llmplex-costs.webp'),
    mcplex: useBaseUrl('img/console/mcplex-dry-run.webp'),
    budgets: useBaseUrl('img/console/quotaplex-budgets.webp'),
  };

  return (
    <div className={styles.card}>
      <div className={styles.cardHeader}>
        <div
          className={styles.tablist}
          role="tablist"
          aria-label="AIPlex Console screens"
        >
          {CONSOLE_TABS.map((tab, i) => {
            const isSelected = tab.id === selected;
            return (
              <button
                key={tab.id}
                ref={setRef(i)}
                id={`${baseId}-console-tab-${tab.id}`}
                type="button"
                role="tab"
                aria-selected={isSelected}
                tabIndex={isSelected ? 0 : -1}
                className={styles.tab}
                onClick={() => setSelected(tab.id)}
                onKeyDown={(e) => onKeyDown(e, i)}
              >
                {tab.label}
              </button>
            );
          })}
        </div>
      </div>

      {CONSOLE_TABS.map((tab) => {
        const isSelected = tab.id === selected;
        return (
          <div
            key={tab.id}
            role="tabpanel"
            aria-labelledby={`${baseId}-console-tab-${tab.id}`}
            tabIndex={isSelected ? 0 : undefined}
            hidden={!isSelected}
          >
            <div className={styles.panelInner}>
              <div className={styles.screenshotFrame}>
                <img
                  src={imgUrls[tab.id]}
                  width={tab.width}
                  height={tab.height}
                  alt={tab.alt}
                  loading={tab.id === 'overview' ? 'eager' : 'lazy'}
                  className={styles.screenshot}
                />
              </div>
              <div className={styles.consoleFooter}>
                <p className={styles.panelNote}>{tab.caption}</p>
                <Link className={styles.inlineLink} to={`/docs/guides/console#${tab.id === 'overview' ? 'workspace' : tab.id === 'costs' ? 'llmplex' : tab.id === 'budgets' ? 'quotaplex' : 'mcplex'}`}>
                  Explore full Console tour <span aria-hidden="true">→</span>
                </Link>
              </div>
            </div>
          </div>
        );
      })}
    </div>
  );
}
