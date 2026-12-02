import { render } from 'preact';
import { App } from './App';
import './styles.css';
import './admin/admin.css';
import './reservation/reservation.css';
import './responsive.css';
import './customer.css';

render(<App />, document.getElementById('app')!);
