/**
 * 用例里 `page.evaluate` 内的 `import('/src/api/mock.ts')` 是**浏览器运行时**由 Vite dev server
 * 提供的路径（拿模块对象好覆盖某个方法），不是打包期模块——tsc 会去解析它并报 TS2307。
 * 这里给 `/src/*` 一个 shorthand 声明（类型 any），让类型检查只管真正的静态 import。
 *
 * 真实的静态 import（`../src/lib/jsonl-records`）不受影响，照常被检查。
 */
declare module '/src/*'
