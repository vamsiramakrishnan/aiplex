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

const INSTALL_TABS = [
  {
    id: 'homebrew',
    label: 'Homebrew',
    command: 'brew install vamsiramakrishnan/tap/aiplex\naiplex dev --detach\naiplex dev try',
    note: 'macOS & Linux. Includes CLI, API server, local mock stack, and stdio MCP server.',
  },
  {
    id: 'shell',
    label: 'Shell',
    command:
      'curl -fsSL https://raw.githubusercontent.com/vamsiramakrishnan/aiplex/main/install.sh | bash\naiplex dev --detach\naiplex dev try',
    note: 'macOS, Linux, or Git Bash on Windows.',
  },
  {
    id: 'source',
    label: 'Source',
    command:
      'git clone https://github.com/vamsiramakrishnan/aiplex.git\ncd aiplex && make console && make build\n./bin/aiplex dev --detach && ./bin/aiplex dev try',
    note: 'Needs Go 1.25+ and Make; add Node 22 (make console) to embed the web Console.',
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
              <CodeBlock language="bash">{tab.command}</CodeBlock>
              <p className={styles.panelNote}>{tab.note}</p>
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
    tab: '1. Try locally',
    title: 'Run models, tools, and agents locally with zero API keys',
    summary:
      'Start the loopback stack in one command. It seeds mock OpenAI, Anthropic, and Gemini surfaces, an MCP server, a local agent, shared skills, and sample access policies.',
    command:
      'aiplex dev --detach\naiplex dev try\naiplex mcp connections call local-tools echo --args \'{"text":"hello"}\'\naiplex marketplace list',
    outcome:
      'Your terminal receives a model reply, prints its X-Aiplex-Request-Id ledger receipt, echoes from local-tools, and lists seeded catalog assets.',
    ctaLabel: '5-minute quickstart',
    ctaTo: '/docs/getting-started/local-development',
  },
  {
    id: 'harness',
    tab: '2. Connect a tool',
    title: 'Connect Claude Code to the local access point',
    summary:
      'Preview the same model and telemetry settings you will write. AIPlex backs up the original files before making changes.',
    command:
      'aiplex connect local --client claude-code --with-telemetry aiplex --dry-run\naiplex connect local --client claude-code --with-telemetry aiplex --write\naiplex connect local --client claude-code --with-telemetry aiplex --check',
    outcome:
      'The check compares your files with the expected configuration. Verify actual traffic separately by looking up a request ID.',
    ctaLabel: 'Connect your coding tool',
    ctaTo: '/docs/getting-started/connect-client',
  },
  {
    id: 'budget',
    tab: '3. Cap spend',
    title: 'Share one USD or request budget across models and MCP tools',
    summary:
      'Create team or per-user budgets with expiring top-ups. QuotaPlex reserves exposure before dispatch, settles confirmed cost, and blocks requests once exhausted.',
    command:
      'aiplex budgets create team-daily --name "Team daily" --unit cost --currency USD --amount 25.00 --window day --group eng --include-tool-calls\naiplex budgets preview --group eng --access-point local\naiplex budgets status team-daily',
    outcome:
      'Models and tool calls draw from one shared allowance; missing usage never turns into a silent $0.00.',
    ctaLabel: 'Budgets & spend guide',
    ctaTo: '/docs/guides/quotaplex',
  },
  {
    id: 'govern',
    tab: '4. Inspect & govern',
    title: 'Explain any request, enforce group rules, and export audits',
    summary:
      'Block frontier models for specific groups, redact PII before prompts leave your network, trace any request by ID, and export tamper-checked SIEM NDJSON.',
    command:
      'aiplex policies deny-model interns-no-opus --group interns --model "claude-opus-*"\naiplex policies explain --model claude-opus-4-6 --group interns --access-point local\naiplex usage records --since 24h -o wide\naiplex audit export --since 7d',
    outcome:
      'Every refusal returns a named policy rule and request ID; operators get full audit trails while prompts and secrets stay out of logs.',
    ctaLabel: 'Policies, hooks & audit guides',
    ctaTo: '/docs/guides/policies-and-safety',
  },
  {
    id: 'branchyard',
    tab: '5. Branchyard',
    title: 'Check capacity before starting another sandbox',
    summary:
      'With an operator account on a configured deployment, inspect the tenant policy and the leases you can see. These commands leave running jobs alone.',
    command: 'aiplex config check\naiplex sandboxes policy get\naiplex sandboxes list',
    outcome:
      'An outstanding lease can hold a slot even after a worker stops responding. Check the worker before reconciling the lease. Model spend has a separate budget.',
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
