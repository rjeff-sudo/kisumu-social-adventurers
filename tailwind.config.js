/** @type {import('tailwindcss').Config} */
module.exports = {
  content: [
    "./internal/web/templates/**/*.{html,js}",
    "./internal/web/static/**/*.{html,js}",
  ],
  theme: {
    extend: {
      colors: {
        primary: {
          50: '#EEF3E8',
          700: '#3E5A2E',
          800: '#2F4A22',
        },
        accent: {
          100: '#FDEBD8',
          500: '#E0731D',
          700: '#B34A06',
        },
        lake: {
          700: '#1F4E79',
        },
        cream: '#F7F4EA',
        ink: '#1B2420',
        muted: '#5B6660',
        cardborder: '#DDD8C6',
      },
      fontFamily: {
        outfit: ['Outfit', 'sans-serif'],
        inter: ['Inter', 'sans-serif'],
      },
    },
  },
  plugins: [],
}
