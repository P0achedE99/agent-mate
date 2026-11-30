import { defineComponent, h, type PropType } from 'vue'

/**
 * 内联 SVG 图标（描边风格，24x24 网格）。
 * 不引入图标库依赖：需要的图标不多，手写路径可控且零体积浪费。
 */
export type IconName =
  | 'plus'
  | 'message'
  | 'sparkles'
  | 'layers'
  | 'bookmark'
  | 'zap'
  | 'list'
  | 'mic'
  | 'wallet'
  | 'settings'
  | 'menu'
  | 'panelRight'
  | 'sun'
  | 'moon'
  | 'monitor'
  | 'eye'
  | 'eyeOff'
  | 'chevronLeft'
  | 'chevronRight'
  | 'chevronDown'
  | 'x'
  | 'check'
  | 'info'
  | 'checkCircle'
  | 'alertTriangle'
  | 'alertCircle'
  | 'send'
  | 'trash'
  | 'pencil'
  | 'copy'
  | 'key'
  | 'user'
  | 'palette'
  | 'image'
  | 'search'
  | 'pin'
  | 'archive'
  | 'more'
  | 'folder'
  | 'folderPlus'
  | 'thumbsUp'
  | 'thumbsDown'
  | 'refresh'
  | 'stop'
  | 'chart'
  | 'keyboard'
  | 'arrowUp'
  | 'arrowDown'
  | 'library'
  | 'video'
  | 'download'
  | 'expand'
  | 'brush'
  | 'eraser'
  | 'undo'
  | 'redo'

interface IconElement {
  tag: 'path' | 'circle' | 'rect'
  attrs: Record<string, string>
}

const p = (d: string): IconElement => ({ tag: 'path', attrs: { d } })
const c = (cx: string, cy: string, r: string): IconElement => ({
  tag: 'circle',
  attrs: { cx, cy, r },
})
const r = (x: string, y: string, w: string, h: string, rx: string): IconElement => ({
  tag: 'rect',
  attrs: { x, y, width: w, height: h, rx },
})

const ICONS: Record<IconName, IconElement[]> = {
  plus: [p('M12 5v14M5 12h14')],
  message: [p('M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z')],
  sparkles: [
    p('M12 3l1.9 5.1L19 10l-5.1 1.9L12 17l-1.9-5.1L5 10l5.1-1.9L12 3z'),
    p('M19 15l.9 2.1L22 18l-2.1.9L19 21l-.9-2.1L16 18l2.1-.9L19 15z'),
  ],
  layers: [p('M12 2 2 7l10 5 10-5-10-5z'), p('M2 17l10 5 10-5'), p('M2 12l10 5 10-5')],
  bookmark: [p('M19 21l-7-5-7 5V5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2z')],
  zap: [p('M13 2 3 14h9l-1 8 10-12h-9l1-8z')],
  list: [p('M8 6h13M8 12h13M8 18h13'), p('M3 6h.01M3 12h.01M3 18h.01')],
  mic: [
    p('M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3z'),
    p('M19 10v2a7 7 0 0 1-14 0v-2'),
    p('M12 19v3'),
  ],
  wallet: [
    r('3', '7', '18', '13', '2'),
    p('M16 3.5H8A3.5 3.5 0 0 0 4.5 7'),
    p('M20 11h-4a2 2 0 0 0 0 4h4'),
  ],
  settings: [p('M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M2 14h4M10 8h4M18 16h4')],
  menu: [p('M4 6h16M4 12h16M4 18h16')],
  panelRight: [r('3', '3', '18', '18', '2'), p('M15 3v18')],
  sun: [
    c('12', '12', '4'),
    p(
      'M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41',
    ),
  ],
  moon: [p('M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z')],
  monitor: [r('2', '3', '20', '14', '2'), p('M8 21h8M12 17v4')],
  eye: [p('M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7z'), c('12', '12', '3')],
  eyeOff: [
    p('M10.73 5.08A9.6 9.6 0 0 1 12 5c6.5 0 10 7 10 7a17.6 17.6 0 0 1-2.29 3.27'),
    p('M6.61 6.61A13.7 13.7 0 0 0 2 12s3.5 7 10 7a9.7 9.7 0 0 0 5.39-1.61'),
    p('M9.88 9.88a3 3 0 1 0 4.24 4.24'),
    p('M2 2l20 20'),
  ],
  chevronLeft: [p('m15 18-6-6 6-6')],
  chevronRight: [p('m9 18 6-6-6-6')],
  chevronDown: [p('m6 9 6 6 6-6')],
  x: [p('M18 6 6 18M6 6l12 12')],
  check: [p('M20 6 9 17l-5-5')],
  info: [c('12', '12', '10'), p('M12 16v-4M12 8h.01')],
  checkCircle: [c('12', '12', '10'), p('m9 12 2 2 4-4')],
  alertTriangle: [
    p('m21.73 18-8-14a2 2 0 0 0-3.46 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3z'),
    p('M12 9v4M12 17h.01'),
  ],
  alertCircle: [c('12', '12', '10'), p('M15 9l-6 6M9 9l6 6')],
  send: [p('m22 2-7 20-4-9-9-4z'), p('M22 2 11 13')],
  trash: [
    p('M3 6h18'),
    p('M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6'),
    p('M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2'),
  ],
  pencil: [p('M17 3a2.83 2.83 0 0 1 4 4L7.5 20.5 2 22l1.5-5.5L17 3z')],
  copy: [
    r('9', '9', '13', '13', '2'),
    p('M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1'),
  ],
  key: [
    p(
      'M21 2l-2 2m-7.61 7.61a5.5 5.5 0 1 1-7.778 7.778 5.5 5.5 0 0 1 7.777-7.777zm0 0L15.5 7.5m0 0 3 3L22 7l-3-3m-3.5 3.5L19 4',
    ),
  ],
  user: [p('M19 21v-2a4 4 0 0 0-4-4H9a4 4 0 0 0-4 4v2'), c('12', '7', '4')],
  palette: [
    c('12', '12', '10'),
    c('8.5', '10.5', '0.5'),
    c('12', '7.5', '0.5'),
    c('15.5', '10.5', '0.5'),
    p(
      'M12 22a10 10 0 1 1 10-10c0 2.2-1.8 3-3.5 3H16a2 2 0 0 0-2 2c0 1 .5 1.5.5 2.5S13.5 22 12 22z',
    ),
  ],
  image: [r('3', '3', '18', '18', '2'), c('8.5', '8.5', '1.5'), p('m21 15-5-5L5 21')],
  search: [c('11', '11', '8'), p('m21 21-4.35-4.35')],
  pin: [
    p('M12 17v5'),
    p(
      'M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V7a1 1 0 0 1 1-1 2 2 0 0 0 0-4H8a2 2 0 0 0 0 4 1 1 0 0 1 1 1z',
    ),
  ],
  archive: [
    r('2', '3', '20', '5', '1'),
    p('M4 8v11a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8'),
    p('M10 12h4'),
  ],
  more: [c('12', '12', '0.5'), c('19', '12', '0.5'), c('5', '12', '0.5')],
  folder: [
    p(
      'M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z',
    ),
  ],
  folderPlus: [
    p(
      'M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z',
    ),
    p('M12 10v6M9 13h6'),
  ],
  thumbsUp: [
    p('M7 10v12'),
    p(
      'M15 5.88 14 10h5.83a2 2 0 0 1 1.92 2.56l-2.33 8A2 2 0 0 1 17.5 22H4a2 2 0 0 1-2-2v-8a2 2 0 0 1 2-2h2.76a2 2 0 0 0 1.79-1.11L12 2a3.13 3.13 0 0 1 3 3.88Z',
    ),
  ],
  thumbsDown: [
    p('M17 14V2'),
    p(
      'M9 18.12 10 14H4.17a2 2 0 0 1-1.92-2.56l2.33-8A2 2 0 0 1 6.5 2H20a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2h-2.76a2 2 0 0 0-1.79 1.11L12 22a3.13 3.13 0 0 1-3-3.88Z',
    ),
  ],
  refresh: [
    p('M3 12a9 9 0 0 1 15.5-6.2L21 8'),
    p('M21 3v5h-5'),
    p('M21 12a9 9 0 0 1-15.5 6.2L3 16'),
    p('M3 21v-5h5'),
  ],
  stop: [r('5', '5', '14', '14', '2')],
  chart: [p('M3 3v18h18'), p('M8 17v-5M13 17V7M18 17v-3')],
  keyboard: [
    r('2', '4', '20', '16', '2'),
    p('M6 8h.01M10 8h.01M14 8h.01M18 8h.01M8 12h.01M12 12h.01M16 12h.01M7 16h10'),
  ],
  arrowUp: [p('M12 19V5'), p('m5 12 7-7 7 7')],
  arrowDown: [p('M12 5v14'), p('m19 12-7 7-7-7')],
  library: [
    p('M4 19.5A2.5 2.5 0 0 1 6.5 17H20'),
    p('M6.5 2H20v20H6.5A2.5 2.5 0 0 1 4 19.5v-15A2.5 2.5 0 0 1 6.5 2z'),
  ],
  video: [r('3', '5', '18', '14', '2'), p('m10 9 5 3-5 3z')],
  download: [p('M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4'), p('m7 10 5 5 5-5'), p('M12 15V3')],
  expand: [
    p('M8 3H5a2 2 0 0 0-2 2v3'),
    p('M21 8V5a2 2 0 0 0-2-2h-3'),
    p('M3 16v3a2 2 0 0 0 2 2h3'),
    p('M16 21h3a2 2 0 0 0 2-2v-3'),
  ],
  brush: [
    p('m9.06 11.9 8.07-8.06a2.85 2.85 0 1 1 4.03 4.03l-8.06 8.08'),
    p(
      'M7.07 14.94c-1.66 0-3 1.35-3 3.02 0 1.33-2.5 1.52-2 2.02 1.08 1.1 2.49 2.02 4 2.02 2.2 0 4-1.8 4-4.04a3.01 3.01 0 0 0-3-3.02z',
    ),
  ],
  eraser: [
    p('m7 21-4.3-4.3c-1-1-1-2.5 0-3.4l9.6-9.6c1-1 2.5-1 3.4 0l5.6 5.6c1 1 1 2.5 0 3.4L13 21'),
    p('M22 21H7'),
    p('m5 11 9 9'),
  ],
  undo: [p('M9 14 4 9l5-5'), p('M4 9h10.5a5.5 5.5 0 0 1 0 11H11')],
  redo: [p('m15 14 5-5-5-5'), p('M20 9H9.5a5.5 5.5 0 0 0 0 11H13')],
}

export const Icon = defineComponent({
  name: 'Icon',
  props: {
    name: { type: String as PropType<IconName>, required: true },
    size: { type: [Number, String] as PropType<number | string>, default: 18 },
    strokeWidth: { type: [Number, String] as PropType<number | string>, default: 2 },
  },
  setup(props) {
    return () =>
      h(
        'svg',
        {
          xmlns: 'http://www.w3.org/2000/svg',
          viewBox: '0 0 24 24',
          width: props.size,
          height: props.size,
          fill: 'none',
          stroke: 'currentColor',
          'stroke-width': props.strokeWidth,
          'stroke-linecap': 'round',
          'stroke-linejoin': 'round',
          'aria-hidden': 'true',
          class: 'shrink-0',
        },
        (ICONS[props.name] ?? []).map((el) => h(el.tag, el.attrs)),
      )
  },
})
