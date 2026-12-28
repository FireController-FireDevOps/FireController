import { ClaudeReading, CodexReading } from './codex-usage';
import { useComputers } from './codex-wait';
import { ReadState } from './workspace';
import './health-board.css';

export default function WorkerUsage() {
  const query = useComputers();
  const items = query.data?.items.filter((item) => item.codex || item.claude || item.claude_expected);
  return (
    <ReadState
      error={query.error}
      loading={query.isPending}
      empty={!items?.length}
      emptyText="No usage readings yet."
      retained
    >
      {items?.map((computer) => (
        <div key={computer.host}>
          <strong>{computer.name || computer.host}</strong>
          <CodexReading computer={computer} />
          <ClaudeReading computer={computer} />
        </div>
      ))}
    </ReadState>
  );
}
