import * as maplibregl from 'maplibre-gl';
import 'maplibre-gl/dist/maplibre-gl.css';
import workerUrl from 'maplibre-gl/dist/maplibre-gl-worker.mjs?url';

// Serve the worker from our own origin. MapLibre's default blob: worker sends no Referer, so the map key's
// referer restriction rejects every tile it fetches.
maplibregl.setWorkerUrl(workerUrl);

// The only module that touches MapLibre, so tests can mock it (it needs WebGL, which jsdom lacks).
export interface MapHandle {
  showPlace(lat: number, lng: number): void;
  destroy(): void;
}

export function createMap(
  container: HTMLElement,
  styleUrl: string,
  center: { lat: number; lng: number },
): MapHandle {
  const map = new maplibregl.Map({
    container,
    style: styleUrl,
    center: [center.lng, center.lat],
    zoom: 11,
  });
  map.addControl(new maplibregl.NavigationControl({ showCompass: false }));
  let marker: maplibregl.Marker | undefined;
  return {
    showPlace(lat, lng) {
      marker?.remove();
      marker = new maplibregl.Marker().setLngLat([lng, lat]).addTo(map);
      map.flyTo({ center: [lng, lat], zoom: 15 });
    },
    destroy() {
      map.remove();
    },
  };
}
