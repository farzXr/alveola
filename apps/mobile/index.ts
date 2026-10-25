// Точка входа приложения: регистрирует корневой компонент под именем
// main (AppRegistry) — его запускает и сборка Android, и Metro в
// разработке.
import { registerRootComponent } from 'expo';
import { App } from './src/App';

registerRootComponent(App);
