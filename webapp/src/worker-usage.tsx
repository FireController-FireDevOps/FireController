import { CodexReading, renderClaudeReading } from './codex-usage';
import { useComputers } from './codex-wait';
import { useMinuteRefresh } from './relative-time';
import { ReadState } from './workspace';
import './health-board.css';

export default function WorkerUsage() {
  const query = useComputers();
  const now = Date.now() / 1000;
  const items = query.data?.items
    .map((computer) => ({ computer, claude: renderClaudeReading(computer, now) }))
    .filter(({ computer, claude }) => computer.codex || claude);
  useMinuteRefresh(!!items?.some(({ claude }) => claude));
  return (
    <ReadState
      error={query.error}
      loading={query.isPending}
      empty={!items?.length}
      emptyText="No usage readings yet."
      retained
    >
      {items?.map(({ computer, claude }) => (
        <div key={computer.host}>
          <strong>{computer.name || computer.host}</strong>
          <CodexReading computer={computer} />
          {claude}
        </div>
      ))}
    </ReadState>
  );
}
