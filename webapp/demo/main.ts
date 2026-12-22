import './install';
import { showPublicStrip } from './notice';

if (import.meta.env.VITE_DEMO_PUBLIC) showPublicStrip();
void import('../src/main');
