import { useMemo, useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import type { CardCost, ProjectConfig } from '../../types';
import { filterCardCosts } from '../../utils/costTableUtils';
import { DeckPanel } from './DeckPanel';
import {
  ESTIMATE_TOOLTIP,
  NO_PRICE_TOOLTIP,
  UNPRICED_MARK,
  UNPRICED_TOOLTIP,
  subscriptionShareTitle,
} from '../../lib/subscription';
import { NoPrice } from '../NoPrice';
import { formatUsd, joinTitles, projectForCardId } from './utils';

interface TopCardsPanelProps {
  cardCosts: CardCost[];
  prefixMap: Map<string, string>;
  projects: ProjectConfig[];
}

const TOP_N = 8;
const PROJECT_PARAM = 'project';

export function TopCardsPanel({ cardCosts, prefixMap, projects }: TopCardsPanelProps) {
  const [search, setSearch] = useState('');
  const [searchParams, setSearchParams] = useSearchParams();
  const urlProject = searchParams.get(PROJECT_PARAM) ?? '';

  // Treat the URL value as inactive unless it matches a known project. This
  // keeps the controlled <select> coherent (Round 1: avoids the unmatched-
  // value warning) and prevents crafted slugs from echoing into footer /
  // empty-state text.
  const selectedProject = projects.some((p) => p.name === urlProject)
    ? urlProject
    : '';

  const handleProjectChange = (next: string) => {
    setSearchParams(
      (prev) => {
        if (next) prev.set(PROJECT_PARAM, next);
        else prev.delete(PROJECT_PARAM);
        return prev;
      },
      { replace: true },
    );
  };

  const projectOptions = useMemo(
    () =>
      [...projects].sort((a, b) =>
        (a.display_name ?? a.name).localeCompare(b.display_name ?? b.name),
      ),
    [projects],
  );

  const selectedLabel = useMemo(() => {
    if (!selectedProject) return '';
    const p = projects.find((x) => x.name === selectedProject);
    return p?.display_name ?? selectedProject;
  }, [selectedProject, projects]);

  const sorted = useMemo(
    () => [...cardCosts].sort((a, b) => b.estimated_cost_usd - a.estimated_cost_usd),
    [cardCosts],
  );
  const projectFiltered = useMemo(
    () =>
      selectedProject
        ? sorted.filter((c) => projectForCardId(c.card_id, prefixMap) === selectedProject)
        : sorted,
    [sorted, selectedProject, prefixMap],
  );
  const filtered = useMemo(
    () => filterCardCosts(projectFiltered, search),
    [projectFiltered, search],
  );
  const top = filtered.slice(0, TOP_N);
  const q = search.trim();
  const isFiltered = !!q || !!selectedProject;

  const footerLabel = q
    ? `Top ${top.length} of ${filtered.length} matching · ${sorted.length} total`
    : selectedProject
      ? `Top ${top.length} of ${filtered.length} in ${selectedLabel} · ${sorted.length} total`
      : `Top ${top.length} of ${sorted.length} cards · 30d`;
  const headBadge = isFiltered
    ? `${top.length} / ${filtered.length}`
    : `${top.length} / ${sorted.length}`;

  const emptyCopy = q
    ? 'No matching cards'
    : selectedProject
      ? `No cards in ${selectedLabel} yet`
      : 'No card costs in the last 30 days';

  const rowStyle = {
    display: 'grid',
    gridTemplateColumns: 'auto 1fr auto',
    gap: 10,
    alignItems: 'center',
    padding: '8px 10px',
    borderRadius: 7,
    textAlign: 'left' as const,
    textDecoration: 'none',
  };

  return (
    <DeckPanel area="topcards" accent="var(--yellow)" title="Top cards" meta={`${headBadge} · 30d`}>
      <div
        className="flex items-center gap-2"
        style={{
          padding: '2px 14px 9px',
          borderBottom: '1px solid var(--bg1)',
          flexShrink: 0,
        }}
      >
        <label htmlFor="topcards-project-filter" className="sr-only">
          Project
        </label>
        <select
          id="topcards-project-filter"
          value={selectedProject}
          onChange={(e) => handleProjectChange(e.target.value)}
          style={{
            backgroundColor: 'var(--bg1)',
            color: 'var(--fg)',
            border: '1px solid var(--bg2)',
            borderRadius: 6,
            padding: '6px 10px',
            fontSize: 12,
            flexShrink: 0,
          }}
        >
          <option value="">All projects</option>
          {projectOptions.map((p) => (
            <option key={p.name} value={p.name}>
              {p.display_name ?? p.name}
            </option>
          ))}
        </select>
        <input
          type="search"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          placeholder="Search by card ID…"
          spellCheck={false}
          autoComplete="off"
          className="apd-search-input"
          style={{
            backgroundColor: 'var(--bg1)',
            color: 'var(--fg)',
            border: '1px solid var(--bg2)',
            flex: 1,
            minWidth: 0,
          }}
        />
      </div>
      <div className="apd-panel-body" style={{ padding: '5px 6px' }}>
        {top.length === 0 ? (
          <div className="apd-panel-empty">{emptyCopy}</div>
        ) : (
          top.map((c) => {
            const project = projectForCardId(c.card_id, prefixMap);
            const subscription = c.subscription_cost_usd ?? 0;
            const noPrice = Boolean(c.has_unpriced) && c.estimated_cost_usd === 0;
            const mark = subscription > 0 ? '≈' : c.has_estimates ? '*' : '';
            const cost = `${formatUsd(c.estimated_cost_usd)}${mark}${c.has_unpriced ? UNPRICED_MARK : ''}`;
            const costTitle = noPrice
              ? NO_PRICE_TOOLTIP
              : joinTitles(
                  subscription > 0
                    ? subscriptionShareTitle(subscription, formatUsd)
                    : c.has_estimates && ESTIMATE_TOOLTIP,
                  c.has_unpriced && UNPRICED_TOOLTIP,
                );
            const idCell = (
              <span
                style={{
                  fontFamily: 'var(--font-mono)',
                  fontSize: 10.5,
                  color: 'var(--grey1)',
                  fontWeight: 500,
                  letterSpacing: '0.04em',
                  whiteSpace: 'nowrap',
                }}
              >
                {c.card_id}
              </span>
            );
            const titleCell = (
              <span
                className="block truncate min-w-0"
                style={{
                  fontSize: 12.5,
                  color: 'var(--fg)',
                  fontWeight: 500,
                  letterSpacing: '-0.005em',
                }}
              >
                {c.card_title}
              </span>
            );
            const costCell = (
              <span
                style={{
                  fontFamily: 'var(--font-mono)',
                  fontSize: 11.5,
                  color: 'var(--yellow)',
                  fontVariantNumeric: 'tabular-nums',
                  letterSpacing: '-0.01em',
                  whiteSpace: 'nowrap',
                }}
                title={costTitle}
              >
                {noPrice ? <NoPrice /> : cost}
              </span>
            );
            return project ? (
              <Link
                key={c.card_id}
                to={`/projects/${encodeURIComponent(project)}?card=${encodeURIComponent(c.card_id)}`}
                className="apd-card-row"
                style={rowStyle}
              >
                {idCell}
                {titleCell}
                {costCell}
              </Link>
            ) : (
              <div
                key={c.card_id}
                className="apd-card-row apd-card-row-static"
                style={rowStyle}
              >
                {idCell}
                {titleCell}
                {costCell}
              </div>
            );
          })
        )}
      </div>
      <div
        className="flex items-center justify-between"
        style={{
          padding: '8px 14px',
          borderTop: '1px solid var(--bg1)',
          fontFamily: 'var(--font-mono)',
          fontSize: 10.5,
          color: 'var(--grey1)',
          letterSpacing: '-0.01em',
          flexShrink: 0,
        }}
      >
        <span>{footerLabel}</span>
        <span style={{ color: 'var(--grey1)' }}>Sorted by cost ↓</span>
      </div>
    </DeckPanel>
  );
}
