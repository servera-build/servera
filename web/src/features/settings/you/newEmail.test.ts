import { expect, test } from 'vitest'
import { aboutNewEmail } from './newEmail'

test('only what is wrong with the new address stands under it', () => {
  expect(aboutNewEmail('another account has this address')).toBe(true)
  expect(aboutNewEmail('enter a valid email address')).toBe(true)
  expect(aboutNewEmail('the code could not be sent: The email server would not deliver to this address')).toBe(true)
  expect(aboutNewEmail("the code could not be sent: Nothing answers at the email server's address")).toBe(false)
  expect(aboutNewEmail("the code could not be sent: The email server's address does not exist")).toBe(false)
  expect(aboutNewEmail('the password is not right')).toBe(false)
})
