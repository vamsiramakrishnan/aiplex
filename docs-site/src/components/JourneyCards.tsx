import type {ComponentType, ReactNode, SVGProps} from 'react';
import Link from '@docusaurus/Link';
import A2aIcon from '@site/src/brand/icons/a2aplex.svg';
import AccessPointIcon from '@site/src/brand/icons/access-point.svg';
import AgentIcon from '@site/src/brand/icons/agent.svg';
import ClientIcon from '@site/src/brand/icons/clientplex.svg';
import IdentityIcon from '@site/src/brand/icons/identity.svg';
import LlmIcon from '@site/src/brand/icons/llmplex.svg';
import McpIcon from '@site/src/brand/icons/mcplex.svg';
import QuotaIcon from '@site/src/brand/icons/quotaplex.svg';
import SkillsIcon from '@site/src/brand/icons/skillsplex.svg';
import UsageIcon from '@site/src/brand/icons/usage.svg';
import styles from './JourneyCards.module.css';

export type JourneyIconName =
  | 'a2aplex'
  | 'access-point'
  | 'agent'
  | 'clientplex'
  | 'identity'
  | 'llmplex'
  | 'mcplex'
  | 'quotaplex'
  | 'skillsplex'
  | 'usage';

const ICONS: Record<JourneyIconName, ComponentType<SVGProps<SVGSVGElement>>> = {
  a2aplex: A2aIcon,
  'access-point': AccessPointIcon,
  agent: AgentIcon,
  clientplex: ClientIcon,
  identity: IdentityIcon,
  llmplex: LlmIcon,
  mcplex: McpIcon,
  quotaplex: QuotaIcon,
  skillsplex: SkillsIcon,
  usage: UsageIcon,
};

export interface JourneyCardItem {
  title: string;
  to: string;
  description: string;
  icon: JourneyIconName;
  eyebrow?: string;
  meta?: string;
}

export interface JourneyCardsProps {
  items: JourneyCardItem[];
  columns?: 2 | 3 | 4;
  ariaLabel?: string;
}

export function JourneyCards({
  items,
  columns = 4,
  ariaLabel = 'User guides',
}: JourneyCardsProps): ReactNode {
  const gridClass =
    columns === 2 ? styles.cols2 : columns === 3 ? styles.cols3 : styles.cols4;

  return (
    <nav aria-label={ariaLabel}>
      <ul className={`${styles.grid} ${gridClass}`}>
        {items.map((item) => {
          const Icon = ICONS[item.icon];
          return (
            <li key={item.to + item.title}>
              <Link to={item.to} className={styles.card}>
                <div className={styles.head}>
                  <span className={styles.iconWrap} aria-hidden="true">
                    <Icon className={styles.icon} focusable="false" />
                  </span>
                  {item.eyebrow ? <span className={styles.eyebrow}>{item.eyebrow}</span> : null}
                </div>
                <div className={styles.titleRow}>
                  <span className={styles.title}>{item.title}</span>
                  <span className={styles.arrow} aria-hidden="true">
                    →
                  </span>
                </div>
                <p className={styles.description}>{item.description}</p>
                {item.meta ? <span className={styles.meta}>{item.meta}</span> : null}
              </Link>
            </li>
          );
        })}
      </ul>
    </nav>
  );
}
